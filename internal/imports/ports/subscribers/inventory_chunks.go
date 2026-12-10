package subscribers

import (
	"context"
	"log/slog"

	"github.com/leadkart/leadkart-go/internal/imports/app/command"
	inventoryevents "github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
)

// HandlerProductsImported is the CI-stable handler name. DO NOT rename.
const HandlerProductsImported = "imports.subscribers.ProductsImported"

// HandlerBatchesImported is the CI-stable handler name. DO NOT rename.
const HandlerBatchesImported = "imports.subscribers.BatchesImported"

// arch-test:idempotency-via-natural-key-precheck — dedup happens one call-frame down: command.RecordChunkHandler.Handle inserts the chunk id into imports.import_chunks (primary key, ON CONFLICT DO NOTHING) in the same tenant transaction as the line, and records nothing when the id is already there.

// InventoryChunksSubscriber records Inventory's catalogue-import chunks on the import log:
// inventory.products_imported.v1 and inventory.batches_imported.v1 (each a committed chunk, landed
// row by row: per-row kinds are never refused whole).
type InventoryChunksSubscriber struct {
	chunkRecorder
}

// NewInventoryChunksSubscriber wires the subscriber. log is required.
func NewInventoryChunksSubscriber(record command.RecordChunkHandler, log *slog.Logger) *InventoryChunksSubscriber {
	if log == nil {
		panic("imports subscribers: NewInventoryChunksSubscriber log required")
	}
	return &InventoryChunksSubscriber{chunkRecorder{record: record, log: log}}
}

// HandleProductsImported is the typed cqrs handler for `inventory.products_imported.v1`.
func (s *InventoryChunksSubscriber) HandleProductsImported(ctx context.Context, evt *inventoryevents.ProductsImportedV1) error {
	return s.chunk(ctx, evt.ChunkFacts, evt.TenantIDClaim.String(), true)
}

// HandleBatchesImported is the typed cqrs handler for `inventory.batches_imported.v1`.
func (s *InventoryChunksSubscriber) HandleBatchesImported(ctx context.Context, evt *inventoryevents.BatchesImportedV1) error {
	return s.chunk(ctx, evt.ChunkFacts, evt.TenantIDClaim.String(), true)
}
