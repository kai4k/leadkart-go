package subscribers

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	importsevents "github.com/leadkart/leadkart-go/internal/imports/integrationevents"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
)

// HandlerHeldRowsReleased is the CI-stable handler name. DO NOT rename.
const HandlerHeldRowsReleased = "orders.subscribers.HeldRowsReleased"

// arch-test:idempotency-via-natural-key — a redelivery lands nothing twice: each row's key is on its
// record after the first delivery, so the second reads it already_there and writes no record, and the
// chunk id is derived from the release id and the kind, so the import log records one chunk.

// HeldRowsReleasedSubscriber lands the held rows of Orders' kinds that a retry released (the cascade,
// design 2026-12-12 §4.2.3): imports.held_rows_released.v1 names the rows of one kind and one import, each
// at the version the inbox read; the kind's own import command lands them as a retry under that import.
// The event reaches every module, so a release of another module's kind is ignored.
type HeldRowsReleasedSubscriber struct {
	accounts    *command.ImportCustomerAccountsHandler
	receivables *command.ImportOpeningReceivablesHandler
}

// NewHeldRowsReleasedSubscriber wires the subscriber; every argument is required.
func NewHeldRowsReleasedSubscriber(accounts *command.ImportCustomerAccountsHandler, receivables *command.ImportOpeningReceivablesHandler) *HeldRowsReleasedSubscriber {
	if accounts == nil || receivables == nil {
		panic("subscribers: NewHeldRowsReleasedSubscriber requires every dependency")
	}
	return &HeldRowsReleasedSubscriber{accounts: accounts, receivables: receivables}
}

// Handle is the typed cqrs handler for `imports.held_rows_released.v1`. The tenant is the message
// envelope's (stamped by the outbox from the writing tenant); a payload naming another is refused outright.
func (s *HeldRowsReleasedSubscriber) Handle(ctx context.Context, evt *importsevents.HeldRowsReleasedV1) error {
	kind := bulkimport.Kind(evt.Kind)
	if kind != bulkimport.KindCustomerAccounts && kind != bulkimport.KindOpeningReceivables {
		return nil // another module's kind
	}
	if !slices.Contains(evt.CascadeKinds, evt.Kind) {
		return nil // the release's authority does not cover the kind: nothing is retried under it
	}
	envelope, ok := tenancy.FromContext(ctx)
	if !ok || envelope.String() != evt.TenantIDClaim.String() {
		return messaging.NonRetryable(fmt.Errorf("orders held rows released: envelope tenant %q does not match payload tenant %s", envelope, evt.TenantIDClaim))
	}
	retry := &bulkimport.RetryOf{Rows: make([]bulkimport.RowRef, len(evt.Rows))}
	for i, r := range evt.Rows {
		retry.Rows[i] = bulkimport.RowRef{RowID: r.RowID, Version: r.Version}
	}
	for _, k := range evt.CascadeKinds {
		if cascade, known := bulkimport.ParseKind(k); known {
			retry.CascadeKinds = append(retry.CascadeKinds, cascade)
		}
	}
	tid, chunk := tenant.ID(evt.TenantIDClaim.String()), releasedChunkID(evt.ReleaseID, kind, evt.ImportID)
	var err error
	switch kind {
	case bulkimport.KindCustomerAccounts:
		_, err = s.accounts.Handle(ctx, command.ImportCustomerAccountsCommand{TenantID: tid, Actor: evt.Actor, Retry: retry, ChunkID: chunk, Released: true})
	default:
		_, err = s.receivables.Handle(ctx, command.ImportOpeningReceivablesCommand{TenantID: tid, Actor: evt.Actor, Retry: retry, ChunkID: chunk, Released: true})
	}
	if err != nil {
		return releasedRetryError(err)
	}
	return nil
}

// releasedChunkID is the chunk a release lands as: derived from the release and what it landed, so a
// redelivery is the same chunk.
func releasedChunkID(release uuid.UUID, kind bulkimport.Kind, importID uuid.UUID) uuid.UUID {
	return uuid.NewSHA1(release, []byte(string(kind)+importID.String()))
}

// releasedRetryError is a failed release as the router retries it: a payload or a record that cannot
// land never will (dead-lettered), a company that changed under the chunk is tried again.
func releasedRetryError(err error) error {
	switch {
	case errors.Is(err, bulkimport.ErrCommandIDRequired), errors.Is(err, bulkimport.ErrRetryWithoutImport):
		return messaging.NonRetryable(fmt.Errorf("orders held rows released: %w", err))
	default:
		return fmt.Errorf("orders held rows released: %w", err)
	}
}
