package subscribers

import (
	"context"

	inventoryevents "github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
)

// HandlerProductsImported is the CI-stable handler name. DO NOT rename.
const HandlerProductsImported = "imports.subscribers.ProductsImported"

// HandlerBatchesImported is the CI-stable handler name. DO NOT rename.
const HandlerBatchesImported = "imports.subscribers.BatchesImported"

// arch-test:idempotency-via-dedup-ledger — apply and record share one tenant transaction and the chunk ledger (imports.import_chunks): ChunkIngest does nothing for a chunk already in it (command.ApplyChunkHandler.Handle, command.RecordChunkHandler.Handle); a refused chunk retried under the same X-Command-Id carries the same chunk id (bulkimport.RefusalChunkID).

// InventoryChunksSubscriber records Inventory's catalogue-import chunks on the import log:
// inventory.products_imported.v1 and inventory.batches_imported.v1 (each a committed chunk, landed
// row by row: per-row kinds are never refused whole).
type InventoryChunksSubscriber struct {
	chunkRecorder
}

// NewInventoryChunksSubscriber wires the subscriber.
func NewInventoryChunksSubscriber(ingest ChunkIngest) *InventoryChunksSubscriber {
	return &InventoryChunksSubscriber{chunkRecorder{ingest: ingest}}
}

// HandleProductsImported is the typed cqrs handler for `inventory.products_imported.v1`.
func (s *InventoryChunksSubscriber) HandleProductsImported(ctx context.Context, evt *inventoryevents.ProductsImportedV1) error {
	return s.chunk(ctx, evt.ChunkFacts, evt.TenantIDClaim.String(), true)
}

// HandleBatchesImported is the typed cqrs handler for `inventory.batches_imported.v1`.
func (s *InventoryChunksSubscriber) HandleBatchesImported(ctx context.Context, evt *inventoryevents.BatchesImportedV1) error {
	return s.chunk(ctx, evt.ChunkFacts, evt.TenantIDClaim.String(), true)
}
