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
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
)

// HandlerHeldRowsReleased is the CI-stable handler name. DO NOT rename.
const HandlerHeldRowsReleased = "inventory.subscribers.HeldRowsReleased"

// arch-test:idempotency-via-natural-key-precheck — a released row lands under its source key: one already landed is already_there, and the chunk id is derived from the release (bulkimport.ReleasedChunkID), so a redelivery is the same chunk to the import log.

// HeldRowsReleasedSubscriber retries, in Inventory's own transaction, the held rows of a catalogue kind
// that a landed key released (imports.held_rows_released.v1, design 2026-12-12 §4.2.3). The event names
// the rows and their versions; each is read again from the inbox, so a row a person dismissed or edited
// since is left for them. Rows of another module's kind are that module's, and are ignored here.
type HeldRowsReleasedSubscriber struct {
	byKind map[bulkimport.Kind]command.ReleasedRowsRetrier
	log    *slog.Logger
}

// NewHeldRowsReleasedSubscriber wires the subscriber over the products and batches imports.
func NewHeldRowsReleasedSubscriber(products, batches command.ReleasedRowsRetrier, log *slog.Logger) *HeldRowsReleasedSubscriber {
	if products == nil || batches == nil || log == nil {
		panic("subscribers: NewHeldRowsReleasedSubscriber retriers and log required")
	}
	return &HeldRowsReleasedSubscriber{log: log, byKind: map[bulkimport.Kind]command.ReleasedRowsRetrier{
		bulkimport.KindProducts: products,
		bulkimport.KindBatches:  batches,
	}}
}

// Handle is the typed cqrs handler for imports.held_rows_released.v1.
func (s *HeldRowsReleasedSubscriber) Handle(ctx context.Context, evt *importsevents.HeldRowsReleasedV1) error {
	kind := bulkimport.Kind(evt.Kind)
	retrier, mine := s.byKind[kind]
	if !mine || len(evt.Rows) == 0 {
		return nil
	}
	if envelope, ok := tenancy.FromContext(ctx); !ok || envelope.String() != evt.TenantIDClaim.String() {
		return messaging.NonRetryable(fmt.Errorf("inventory held-rows-released: envelope tenant %q does not match payload tenant %s", envelope, evt.TenantIDClaim))
	}
	refs := make([]bulkimport.RowRef, len(evt.Rows))
	for i, r := range evt.Rows {
		refs[i] = bulkimport.RowRef{RowID: r.RowID, Version: r.Version}
	}
	out, err := retrier.RetryReleased(ctx, command.RetryReleasedCommand{
		TenantID:     tenant.ID(evt.TenantIDClaim.String()),
		Actor:        evt.Actor,
		ImportID:     evt.ImportID,
		ChunkID:      bulkimport.ReleasedChunkID(evt.ReleaseID, kind, evt.ImportID),
		CascadeKinds: bulkimport.ParseKinds(evt.CascadeKinds),
		Rows:         refs,
	})
	for _, sk := range out.Skipped {
		s.log.WarnContext(ctx, "inventory: a released row was left in the inbox", "kind", evt.Kind, "row_id", sk.Ref.RowID, "version", sk.Ref.Version, "reason", sk.Reason.Error())
	}
	if err != nil {
		return releasedRetryError(evt.Kind, err)
	}
	return nil
}

// releasedRetryError is a failed release as the router retries it: one outside its own cascade, or a
// request the kernel can never accept, goes to the dead letter; anything else (a read that failed, a
// company that changed under the chunk, a row that is not the release's) is tried again.
func releasedRetryError(kind string, err error) error {
	err = fmt.Errorf("inventory held-rows-released %s: %w", kind, err)
	if errors.Is(err, bulkimport.ErrReleaseOutsideCascade) || errors.Is(err, bulkimport.ErrCommandIDRequired) || errors.Is(err, bulkimport.ErrRetryWithoutImport) {
		return messaging.NonRetryable(err)
	}
	return err
}
