package subscribers

import (
	"context"

	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// HandlerCustomerAccountsImported is the CI-stable handler name. DO NOT rename.
const HandlerCustomerAccountsImported = "imports.subscribers.CustomerAccountsImported"

// HandlerOpeningReceivablesImported is the CI-stable handler name. DO NOT rename.
const HandlerOpeningReceivablesImported = "imports.subscribers.OpeningReceivablesImported"

// arch-test:idempotency-via-dedup-ledger — apply and record share one tenant transaction and the chunk ledger (imports.import_chunks): ChunkIngest does nothing for a chunk already in it (command.ApplyChunkHandler.Handle, command.RecordChunkHandler.Handle); a refused chunk retried under the same X-Command-Id carries the same chunk id (bulkimport.RefusalChunkID).

// OrdersChunksSubscriber takes in Orders' workbook chunks, for the inbox and the import log:
// orders.customer_accounts_imported.v1 and orders.opening_receivables_imported.v1 (a landed chunk of
// either kind, or a retry from the Import inbox). A per-row chunk is never refused whole, so there is no
// refusal event.
type OrdersChunksSubscriber struct {
	chunkRecorder
}

// NewOrdersChunksSubscriber wires the subscriber.
func NewOrdersChunksSubscriber(ingest ChunkIngest) *OrdersChunksSubscriber {
	return &OrdersChunksSubscriber{chunkRecorder{ingest: ingest}}
}

// HandleCustomerAccountsImported is the typed cqrs handler for `orders.customer_accounts_imported.v1`.
func (s *OrdersChunksSubscriber) HandleCustomerAccountsImported(ctx context.Context, evt *ordersevents.CustomerAccountsImportedV1) error {
	return s.chunk(ctx, evt.ChunkFacts, evt.TenantIDClaim.String(), true)
}

// HandleOpeningReceivablesImported is the typed cqrs handler for `orders.opening_receivables_imported.v1`.
func (s *OrdersChunksSubscriber) HandleOpeningReceivablesImported(ctx context.Context, evt *ordersevents.OpeningReceivablesImportedV1) error {
	return s.chunk(ctx, evt.ChunkFacts, evt.TenantIDClaim.String(), true)
}
