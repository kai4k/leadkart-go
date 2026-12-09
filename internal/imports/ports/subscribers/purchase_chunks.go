package subscribers

import (
	"context"
	"log/slog"

	"github.com/leadkart/leadkart-go/internal/imports/app/command"
	purchaseevents "github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
)

// HandlerSuppliersImported is the CI-stable handler name. DO NOT rename.
const HandlerSuppliersImported = "imports.subscribers.SuppliersImported"

// arch-test:idempotency-via-natural-key-precheck — dedup happens one call-frame down: command.RecordChunkHandler.Handle inserts the chunk id into imports.import_chunks (primary key, ON CONFLICT DO NOTHING) in the same tenant transaction as the line, and records nothing when the id is already there.

// PurchaseChunksSubscriber records Purchase's supplier-import chunks on the import log:
// purchase.suppliers_imported.v1 (a committed chunk, or a retry from the Import inbox).
type PurchaseChunksSubscriber struct {
	record command.RecordChunkHandler
	log    *slog.Logger
}

// NewPurchaseChunksSubscriber wires the subscriber. log is required.
func NewPurchaseChunksSubscriber(record command.RecordChunkHandler, log *slog.Logger) *PurchaseChunksSubscriber {
	if log == nil {
		panic("imports subscribers: NewPurchaseChunksSubscriber log required")
	}
	return &PurchaseChunksSubscriber{record: record, log: log}
}

// HandleSuppliersImported is the typed cqrs handler for `purchase.suppliers_imported.v1`.
func (s *PurchaseChunksSubscriber) HandleSuppliersImported(ctx context.Context, evt *purchaseevents.SuppliersImportedV1) error {
	return recordChunk(ctx, s.record, s.log, evt.ChunkFacts, evt.TenantIDClaim, true)
}
