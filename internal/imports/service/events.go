package service

import (
	"log/slog"
	"time"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/imports/adapters"
	"github.com/leadkart/leadkart-go/internal/imports/app/command"
	"github.com/leadkart/leadkart-go/internal/imports/ports/subscribers"
)

// NewEventHandlers wires the chunk subscribers the worker runs: the inbox's apply (its claimed-keys
// read model, its rows and the cascade's outbox) and the log's record, one ingest every kind's
// subscriber hands its chunk to, in one transaction per chunk.
func NewEventHandlers(pool *pgxpool.Pool, tx *pg.Transactor, now func() time.Time, logger *slog.Logger) []cqrs.EventHandler {
	log := adapters.NewImportLogRepository(pool, tx)
	outbox := adapters.NewOutboxEnqueuer()
	apply := command.NewApplyChunkHandler(log.Chunks(), adapters.NewClaimedKeys(pool, tx),
		adapters.NewInboxRepository(pool, tx), outbox, now, logger)
	ingest := subscribers.NewChunkIngest(tx, apply, command.NewRecordChunkHandler(log.Chunks(), log, outbox))

	// identity.members_imported.v1 / identity.member_import_refused.v1: the team import's log line.
	handlers := subscribers.Handlers(subscribers.NewIdentityChunksSubscriber(ingest))
	// purchase.suppliers_imported.v1 / purchase.opening_payables_imported.v1
	handlers = append(handlers, subscribers.PurchaseHandlers(subscribers.NewPurchaseChunksSubscriber(ingest))...)
	// inventory.products_imported.v1 / inventory.batches_imported.v1
	handlers = append(handlers, subscribers.InventoryHandlers(subscribers.NewInventoryChunksSubscriber(ingest))...)
	// orders.customer_accounts_imported.v1 / orders.opening_receivables_imported.v1
	handlers = append(handlers, subscribers.OrdersHandlers(subscribers.NewOrdersChunksSubscriber(ingest))...)
	// crm.customers_imported.v1
	return append(handlers, subscribers.CRMHandlers(subscribers.NewCRMChunksSubscriber(ingest))...)
}
