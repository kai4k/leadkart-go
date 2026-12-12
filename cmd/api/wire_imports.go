// imports_wiring.go — the composition root of the imports module (the import log, ADR 0080; the
// source-key ledger and the Import inbox, ADR 0081): its repositories and the handlers built on them.
// The API serves the reads and builds the one bridges.ImportLedger the per-row kinds land through
// (importLedger, in the importDeps handed to each kind's app builder); the worker records the chunks.
package main

import (
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	importsadapters "github.com/leadkart/leadkart-go/internal/imports/adapters"
	importsapp "github.com/leadkart/leadkart-go/internal/imports/app"
	importscommand "github.com/leadkart/leadkart-go/internal/imports/app/command"
	importsquery "github.com/leadkart/leadkart-go/internal/imports/app/query"
	importsinbox "github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
	inventoryapp "github.com/leadkart/leadkart-go/internal/inventory/app"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
	purchaseapp "github.com/leadkart/leadkart-go/internal/purchase/app"
)

// wireImports wires the imports module. now is the readers' clock (a running import idle past
// importlog.StaleAfter reads stopped) and the ledger and inbox steps' clock. The inbox retry lands
// through the per-row kinds' handlers, built after this app: withInboxRetry adds it.
func wireImports(deps hostDeps) importsapp.Application {
	pool, tx, now := deps.Pool, deps.Tx, deps.Now
	log := importsadapters.NewImportLogRepository(pool, tx)
	keys := importsadapters.NewSourceKeyLedger(pool, tx)
	rows := importsadapters.NewInboxRepository(pool, tx)
	return importsapp.Application{
		Commands: importsapp.Commands{
			RecordChunk: importscommand.NewRecordChunkHandler(tx, log.Chunks(), log),
			LandRows: importscommand.NewLandRowsHandler(keys, rows, now,
				func() importsinbox.ID { return importsinbox.ID(ids.NewV7().String()) }),
			DismissRow: importscommand.NewDismissRowHandler(tx, rows, now),
		},
		Queries: importsapp.Queries{
			ListImports: importsquery.NewListImportsHandler(log, now),
			GetImport:   importsquery.NewGetImportHandler(log, now),
			KnownKeys:   importsquery.NewKnownKeysHandler(keys),
			ListInbox:   importsquery.NewListInboxHandler(rows),
			GetInboxRow: importsquery.NewGetInboxRowHandler(rows),
		},
	}
}

// importLedger is the per-row kinds' view of the imports module (bulkimport.Ledger, ADR 0081): the one
// bridge over its LandRows command and KnownKeys query. main builds it once, in importDeps, and each
// per-row kind's app builder (Purchase, Inventory, Orders) takes it from there; nothing else carries it.
func importLedger(a importsapp.Application) bulkimport.Ledger {
	return bridges.ImportLedger{Lands: a.Commands.LandRows, Keys: a.Queries.KnownKeys}
}

// importDeps are the pieces every per-row import kind shares (ADR 0081), built once in main and passed
// to each module's app builder: the imports module's ledger (each bulk route spends the per-company budget at its port). A
// zero importDeps (a fixture that imports nothing) leaves the kinds unwired.
type importDeps struct {
	Ledger bulkimport.Ledger
	// InboxRow is the inbox read a module's retry takes its held row from, through bridges.HeldRows
	// (nil leaves the retry unwired).
	InboxRow *importsquery.GetInboxRowHandler
}

// withInboxRetry wires the Import inbox's retry (ADR 0081) once every per-row kind's import handler is
// built: each kind's rows land again through that handler in its retry mode (bridges.ImportLanders),
// inside the retry's tenant transaction. main calls it after Purchase, Inventory and Orders, before the
// imports module is served; a fixture that serves the module without it never mounts the retry route.
func withInboxRetry(pool *pgxpool.Pool, now func() time.Time, a importsapp.Application, h bridges.ImportHandlers) importsapp.Application {
	tx := pg.NewTransactor(pool)
	retry := importscommand.NewRetryRowHandler(tx, importsadapters.NewInboxRepository(pool, tx),
		importsadapters.NewImportLogRepository(pool, tx), bridges.ImportLanders(h), now)
	a.Commands.RetryRow = &retry
	return a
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
// imports module first (its ledger, in importDeps, goes to each kind's builder), then Inventory,
// Orders and Purchase, then the Import inbox's retry over every kind's handler (withInboxRetry). main and the e2e fixtures build them here and nowhere else.
func wireImporting(deps hostDeps) importingApps {
	imports := wireImports(deps)
	kinds := importDeps{Ledger: importLedger(imports), InboxRow: &imports.Queries.GetInboxRow}
	apps := importingApps{
		Imports:   imports,
		Inventory: wireInventory(deps, kinds),
		Orders:    wireOrders(deps, kinds),
		Purchase:  wirePurchase(deps, kinds),
	}
	apps.Imports = withInboxRetry(deps.Pool, deps.Now, imports, apps.handlers())
	return apps
}

// handlers are the per-row kinds' import handlers the Import inbox's retry lands through.
func (a importingApps) handlers() bridges.ImportHandlers {
	return bridges.ImportHandlers{
		Suppliers:        a.Purchase.Commands.ImportSuppliers,
		Products:         a.Inventory.Commands.ImportProducts,
		Batches:          a.Inventory.Commands.ImportBatches,
		CustomerAccounts: a.Orders.Commands.ImportCustomerAccounts,
		OpeningBills:     a.Orders.Commands.ImportOpeningBills,
	}
}
