package subscribers

import (
	"context"
	"log/slog"

	"github.com/leadkart/leadkart-go/internal/imports/app/command"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// HandlerCustomerAccountsImported is the CI-stable handler name. DO NOT rename.
const HandlerCustomerAccountsImported = "imports.subscribers.CustomerAccountsImported"

// arch-test:idempotency-via-natural-key-precheck — dedup happens one call-frame down: command.RecordChunkHandler.Handle inserts the chunk id into imports.import_chunks (primary key, ON CONFLICT DO NOTHING) in the same tenant transaction as the line, and records nothing when the id is already there.

// OrdersChunksSubscriber records Orders' workbook chunks on the import log:
// orders.customer_accounts_imported.v1 (a landed customer_accounts chunk, or a retry from the
// Import inbox). A per-row chunk is never refused whole, so there is no refusal event.
type OrdersChunksSubscriber struct {
	chunkRecorder
}

// NewOrdersChunksSubscriber wires the subscriber. log is required.
func NewOrdersChunksSubscriber(record command.RecordChunkHandler, log *slog.Logger) *OrdersChunksSubscriber {
	if log == nil {
		panic("imports subscribers: NewOrdersChunksSubscriber log required")
	}
	return &OrdersChunksSubscriber{chunkRecorder{record: record, log: log}}
}

// HandleCustomerAccountsImported is the typed cqrs handler for `orders.customer_accounts_imported.v1`.
func (s *OrdersChunksSubscriber) HandleCustomerAccountsImported(ctx context.Context, evt *ordersevents.CustomerAccountsImportedV1) error {
	return s.chunk(ctx, evt.ChunkFacts, evt.TenantID, true)
}
