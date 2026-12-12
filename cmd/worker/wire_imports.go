// wire_imports.go — the worker side of the imports module: the import log (ADR 0080) fed by every
// kind's chunk events, each chunk counted once (the chunk ledger).
package main

import (
	importsadapters "github.com/leadkart/leadkart-go/internal/imports/adapters"
	importscommand "github.com/leadkart/leadkart-go/internal/imports/app/command"
	importssubscribers "github.com/leadkart/leadkart-go/internal/imports/ports/subscribers"
)

// wireImports wires the import log's chunk subscribers.
func wireImports(deps hostDeps) moduleWiring {
	pool, tx, logger := deps.Pool, deps.Tx, deps.Log
	// identity.members_imported.v1 / identity.member_import_refused.v1 -> the import log (ADR 0080): one
	// line per import, each chunk counted once (the chunk ledger). Later kinds add their pair here.
	importLog := importsadapters.NewImportLogRepository(pool, tx)
	importsIdentityChunksSub := importssubscribers.NewIdentityChunksSubscriber(
		importscommand.NewRecordChunkHandler(tx, importLog.Chunks(), importLog), logger)
	// purchase.suppliers_imported.v1 -> the import log (ADR 0081): a supplier import's committed chunks and
	// inbox retries.
	importsPurchaseChunksSub := importssubscribers.NewPurchaseChunksSubscriber(
		importscommand.NewRecordChunkHandler(tx, importLog.Chunks(), importLog), logger)
	// inventory.products_imported.v1 / inventory.batches_imported.v1 -> the same import log.
	importsInventoryChunksSub := importssubscribers.NewInventoryChunksSubscriber(
		importscommand.NewRecordChunkHandler(tx, importLog.Chunks(), importLog), logger)
	// orders.customer_accounts_imported.v1 / orders.opening_bills_imported.v1 -> the same log line (ADR 0081).
	importsOrdersChunksSub := importssubscribers.NewOrdersChunksSubscriber(
		importscommand.NewRecordChunkHandler(tx, importLog.Chunks(), importLog), logger)

	handlers := importssubscribers.Handlers(importsIdentityChunksSub)
	handlers = append(handlers, importssubscribers.PurchaseHandlers(importsPurchaseChunksSub)...)
	handlers = append(handlers, importssubscribers.InventoryHandlers(importsInventoryChunksSub)...)
	handlers = append(handlers, importssubscribers.OrdersHandlers(importsOrdersChunksSub)...)
	return moduleWiring{handlers: handlers}
}
