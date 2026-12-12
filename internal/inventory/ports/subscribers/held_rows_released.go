package subscribers

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	importsevents "github.com/leadkart/leadkart-go/internal/imports/integrationevents"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
)

// HandlerHeldRowsReleased is the CI-stable handler name. DO NOT rename.
const HandlerHeldRowsReleased = "inventory.subscribers.HeldRowsReleased"

// arch-test:idempotency-via-natural-key-precheck — a released row lands under its source key: one already landed is already_there, and the chunk id is derived from the release (uuid v5 over release id, kind and import), so a redelivery is the same chunk to the import log.

// HeldRowsReleasedSubscriber retries, in Inventory's own transaction, the held rows of a catalogue kind
// that a landed key released (imports.held_rows_released.v1, design 2026-12-12 §4.2.3). Rows of
// another module's kind are that module's, and are ignored here.
type HeldRowsReleasedSubscriber struct {
	byKind map[bulkimport.Kind]command.ReleasedRowsRetrier
}

// NewHeldRowsReleasedSubscriber wires the subscriber over the products and batches imports.
func NewHeldRowsReleasedSubscriber(products, batches command.ReleasedRowsRetrier) *HeldRowsReleasedSubscriber {
	if products == nil || batches == nil {
		panic("subscribers: NewHeldRowsReleasedSubscriber retriers required")
	}
	return &HeldRowsReleasedSubscriber{byKind: map[bulkimport.Kind]command.ReleasedRowsRetrier{
		bulkimport.KindProducts: products,
		bulkimport.KindBatches:  batches,
	}}
}

// Handle is the typed cqrs handler for imports.held_rows_released.v1.
func (s *HeldRowsReleasedSubscriber) Handle(ctx context.Context, evt *importsevents.HeldRowsReleasedV1) error {
	retrier, mine := s.byKind[bulkimport.Kind(evt.Kind)]
	if !mine || len(evt.Rows) == 0 {
		return nil
	}
	if envelope, ok := tenancy.FromContext(ctx); !ok || envelope.String() != evt.TenantIDClaim.String() {
		return messaging.NonRetryable(fmt.Errorf("inventory held-rows-released: envelope tenant %q does not match payload tenant %s", envelope, evt.TenantIDClaim))
	}
	cascade := make([]bulkimport.Kind, len(evt.CascadeKinds))
	for i, k := range evt.CascadeKinds {
		cascade[i] = bulkimport.Kind(k)
	}
	rows := make([]command.ReleasedRow, len(evt.Rows))
	for i, r := range evt.Rows {
		rows[i] = command.ReleasedRow{RowID: r.RowID, Version: r.Version, Payload: r.Payload}
	}
	_, err := retrier.RetryReleased(ctx, command.RetryReleasedCommand{
		TenantID:     tenant.ID(evt.TenantIDClaim.String()),
		Actor:        evt.Actor,
		ImportID:     evt.ImportID,
		ChunkID:      uuid.NewSHA1(evt.ReleaseID, []byte(evt.Kind+evt.ImportID.String())),
		CascadeKinds: cascade,
		Rows:         rows,
	})
	if err != nil {
		return fmt.Errorf("inventory held-rows-released %s: %w", evt.Kind, err)
	}
	return nil
}
