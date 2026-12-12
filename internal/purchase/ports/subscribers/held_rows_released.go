package subscribers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	importsevents "github.com/leadkart/leadkart-go/internal/imports/integrationevents"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
)

// HandlerHeldRowsReleased is the CI-stable handler name. DO NOT rename.
const HandlerHeldRowsReleased = "purchase.subscribers.HeldRowsReleased"

// arch-test:idempotency-via-natural-key-precheck — a redelivery retries the same rows: a row that landed is
// a key its record now carries, so the kind's command answers it already_there and writes nothing; the chunk
// id is derived from the release (uuid.NewSHA1), so the import log counts the replayed chunk once.

// HeldRowsReleasedSubscriber lands the held rows an imports release names, for the kinds Purchase owns
// (suppliers, opening_payables): the cascade of design 2026-12-12 §4.2.3. A retry that landed a supplier
// releases the opening payables waiting for it; the imports module publishes the release and each kind's
// owning module retries its own rows.
type HeldRowsReleasedSubscriber struct {
	suppliers command.ImportSuppliersHandler
	payables  command.ImportOpeningPayableRowsHandler
	log       *slog.Logger
}

// NewHeldRowsReleasedSubscriber wires the subscriber. log is required.
func NewHeldRowsReleasedSubscriber(suppliers command.ImportSuppliersHandler, payables command.ImportOpeningPayableRowsHandler, log *slog.Logger) *HeldRowsReleasedSubscriber {
	if log == nil {
		panic("subscribers: NewHeldRowsReleasedSubscriber log required")
	}
	return &HeldRowsReleasedSubscriber{suppliers: suppliers, payables: payables, log: log}
}

// Handle is the typed cqrs handler for `imports.held_rows_released.v1`. Another module's kind is none of its
// business (nil). A row a person made stale since the release (edited, dismissed or landed meanwhile, or whose
// payload is no row) is skipped and logged, and the other rows of the release land; a row that is not the
// release's to land, an unbound reader or a failure to land is returned and retried; a kind outside its cascade
// is dead-lettered at once.
func (h *HeldRowsReleasedSubscriber) Handle(ctx context.Context, evt *importsevents.HeldRowsReleasedV1) error {
	kind := bulkimport.Kind(evt.Kind)
	if kind != bulkimport.KindSuppliers && kind != bulkimport.KindOpeningPayables {
		return nil
	}
	envelope, ok := tenancy.FromContext(ctx)
	if !ok || envelope.String() != evt.TenantIDClaim.String() {
		return messaging.NonRetryable(fmt.Errorf("purchase held rows released: envelope tenant %q does not match payload tenant %s", envelope, evt.TenantIDClaim))
	}
	retry := &bulkimport.RetryOf{Rows: make([]bulkimport.RowRef, len(evt.Rows)), CascadeKinds: bulkimport.ParseKinds(evt.CascadeKinds)}
	for i, r := range evt.Rows {
		retry.Rows[i] = bulkimport.RowRef{RowID: r.RowID, Version: r.Version}
	}
	tid := tenant.ID(evt.TenantIDClaim.String())
	// The chunk is the release's: a redelivery is the same chunk to the import log.
	chunkID := bulkimport.ReleasedChunkID(evt.ReleaseID, kind, evt.ImportID)
	// A row gone stale since the release (dismissed, edited, landed, no longer a row) is skipped and told
	// here; the rest of the group lands. Nothing left lands nothing, and records no chunk.
	var (
		out bulkimport.LandingResult
		err error
	)
	if kind == bulkimport.KindSuppliers {
		out, err = h.suppliers.Handle(ctx, command.ImportSuppliersCommand{TenantID: tid, Actor: evt.Actor, Retry: retry, ChunkID: chunkID, Released: true})
	} else {
		out, err = h.payables.Handle(ctx, command.ImportOpeningPayableRowsCommand{TenantID: tid, Actor: evt.Actor, Retry: retry, ChunkID: chunkID, Released: true})
	}
	for _, sk := range out.Skipped {
		h.log.WarnContext(ctx, "purchase: a released row was left in the inbox", "release_id", evt.ReleaseID.String(), "kind", evt.Kind,
			"import_id", evt.ImportID.String(), "row_id", sk.Ref.RowID.String(), "version", sk.Ref.Version, "reason", sk.Reason.Error())
	}
	switch {
	case err == nil:
		return nil
	case errors.Is(err, bulkimport.ErrReleaseOutsideCascade):
		// A release of a kind outside its own cascade: redelivery cannot cure it (an imports bug made visible).
		return messaging.NonRetryable(fmt.Errorf("purchase held rows released: %w", err))
	default:
		// Including a row that is not the release's to land (bulkimport.ErrReleasedRowAbsent) and an unbound
		// or failing reader: retried, then dead-lettered, never acknowledged.
		return fmt.Errorf("purchase held rows released: %w", err)
	}
}
