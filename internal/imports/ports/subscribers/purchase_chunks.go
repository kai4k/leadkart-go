package subscribers

import (
	"context"

	purchaseevents "github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
)

// HandlerSuppliersImported is the CI-stable handler name. DO NOT rename.
const HandlerSuppliersImported = "imports.subscribers.SuppliersImported"

// HandlerOpeningPayablesImported is the CI-stable handler name. DO NOT rename.
const HandlerOpeningPayablesImported = "imports.subscribers.OpeningPayablesImported"

// arch-test:idempotency-via-dedup-ledger — apply and record share one tenant transaction and the chunk ledger (imports.import_chunks): ChunkIngest does nothing for a chunk already in it (command.ApplyChunkHandler.Handle, command.RecordChunkHandler.Handle); a refused chunk retried under the same X-Command-Id carries the same chunk id (bulkimport.RefusalChunkID).

// PurchaseChunksSubscriber takes in Purchase's workbook chunks, for the inbox and the import log:
// purchase.suppliers_imported.v1 and purchase.opening_payables_imported.v1 (a landed chunk, or a retry
// from the Import inbox). A per-row chunk is never refused whole, so there is no refusal event.
type PurchaseChunksSubscriber struct {
	chunkRecorder
}

// NewPurchaseChunksSubscriber wires the subscriber.
func NewPurchaseChunksSubscriber(ingest ChunkIngest) *PurchaseChunksSubscriber {
	return &PurchaseChunksSubscriber{chunkRecorder{ingest: ingest}}
}

// HandleSuppliersImported is the typed cqrs handler for `purchase.suppliers_imported.v1`.
func (s *PurchaseChunksSubscriber) HandleSuppliersImported(ctx context.Context, evt *purchaseevents.SuppliersImportedV1) error {
	return s.chunk(ctx, evt.ChunkFacts, evt.TenantIDClaim.String(), true)
}

// HandleOpeningPayablesImported is the typed cqrs handler for `purchase.opening_payables_imported.v1`.
func (s *PurchaseChunksSubscriber) HandleOpeningPayablesImported(ctx context.Context, evt *purchaseevents.OpeningPayablesImportedV1) error {
	return s.chunk(ctx, evt.ChunkFacts, evt.TenantIDClaim.String(), true)
}
