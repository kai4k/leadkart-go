// wire_imports.go — the worker side of the imports module: every per-row kind's chunk events feed the
// import log (ADR 0080) and the Import inbox (ADR 0081, design 2026-12-12 §4.2.3) in one transaction per
// chunk, each chunk applied and counted once (the chunk ledger).
package main

import (
	"github.com/leadkart/leadkart-go/internal/common/ids"
	importsadapters "github.com/leadkart/leadkart-go/internal/imports/adapters"
	importscommand "github.com/leadkart/leadkart-go/internal/imports/app/command"
	importsinbox "github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
	importssubscribers "github.com/leadkart/leadkart-go/internal/imports/ports/subscribers"
)

// wireImports wires the chunk subscribers: the inbox's apply (its claimed-keys read model, its rows and
// the cascade's outbox) and the log's record, one ingest every kind's subscriber hands its chunk to.
func wireImports(deps hostDeps) moduleWiring {
	pool, tx, logger := deps.Pool, deps.Tx, deps.Log
	importLog := importsadapters.NewImportLogRepository(pool, tx)
	apply := importscommand.NewApplyChunkHandler(importLog.Chunks(), importsadapters.NewClaimedKeys(pool, tx),
		importsadapters.NewInboxRepository(pool, tx), importsadapters.NewOutboxEnqueuer(), deps.Now,
		func() importsinbox.ID { return importsinbox.ID(ids.NewV7().String()) }, logger)
	ingest := importssubscribers.NewChunkIngest(tx, apply, importscommand.NewRecordChunkHandler(importLog.Chunks(), importLog))

	// identity.members_imported.v1 / identity.member_import_refused.v1: the team import's log line.
	handlers := importssubscribers.Handlers(importssubscribers.NewIdentityChunksSubscriber(ingest))
	// purchase.suppliers_imported.v1 / purchase.opening_payables_imported.v1
	handlers = append(handlers, importssubscribers.PurchaseHandlers(importssubscribers.NewPurchaseChunksSubscriber(ingest))...)
	// inventory.products_imported.v1 / inventory.batches_imported.v1
	handlers = append(handlers, importssubscribers.InventoryHandlers(importssubscribers.NewInventoryChunksSubscriber(ingest))...)
	// orders.customer_accounts_imported.v1 / orders.opening_receivables_imported.v1
	handlers = append(handlers, importssubscribers.OrdersHandlers(importssubscribers.NewOrdersChunksSubscriber(ingest))...)
	// crm.customers_imported.v1
	handlers = append(handlers, importssubscribers.CRMHandlers(importssubscribers.NewCRMChunksSubscriber(ingest))...)
	return moduleWiring{handlers: handlers}
}
