// wire_imports.go — the composition root of the imports module (the import log, ADR 0080, and the
// Import inbox, ADR 0081): its repositories and the handlers built on them. The API serves the reads
// and the row edit and dismissal; the worker records the chunks and projects them into the inbox. Each
// per-row kind's module keeps its own keys and retries its own rows (design 2026-12-12 §4.2.3).
package main

import (
	importsadapters "github.com/leadkart/leadkart-go/internal/imports/adapters"
	importsapp "github.com/leadkart/leadkart-go/internal/imports/app"
	importscommand "github.com/leadkart/leadkart-go/internal/imports/app/command"
	importsquery "github.com/leadkart/leadkart-go/internal/imports/app/query"
	inventoryapp "github.com/leadkart/leadkart-go/internal/inventory/app"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
	purchaseapp "github.com/leadkart/leadkart-go/internal/purchase/app"
)

// wireImports wires the imports module. Its readers read the clock (a running import idle past
// importlog.StaleAfter reads stopped) and the inbox steps use it too.
func wireImports(deps hostDeps) importsapp.Application {
	pool, tx, now := deps.Pool, deps.Tx, deps.Now
	log := importsadapters.NewImportLogRepository(pool, tx)
	rows := importsadapters.NewInboxRepository(pool, tx)
	return importsapp.Application{
		Commands: importsapp.Commands{
			DismissRow: importscommand.NewDismissRowHandler(tx, rows, now),
			EditRow:    importscommand.NewEditRowHandler(rows, now),
		},
		Queries: importsapp.Queries{
			ListImports: importsquery.NewListImportsHandler(log, now),
			GetImport:   importsquery.NewGetImportHandler(log, now),
			ListInbox:   importsquery.NewListInboxHandler(rows),
			GetInboxRow: importsquery.NewGetInboxRowHandler(rows),
			GetHeldRow:  importsquery.NewGetHeldRowHandler(rows),
		},
	}
}

// importingApps are the imports module and the modules whose workbook kinds land through it (ADR 0081),
// as the API serves them.
type importingApps struct {
	Imports   importsapp.Application
	Inventory inventoryapp.Application
	Orders    ordersapp.Application
	Purchase  purchaseapp.Application
}

// wireImporting is the one composition of the imports module with the per-row kinds' modules: the
// imports module, then Inventory, Orders and Purchase. main and the e2e fixtures build them here and
// nowhere else.
func wireImporting(deps hostDeps) importingApps {
	return importingApps{
		Imports:   wireImports(deps),
		Inventory: wireInventory(deps),
		Orders:    wireOrders(deps),
		Purchase:  wirePurchase(deps),
	}
}
