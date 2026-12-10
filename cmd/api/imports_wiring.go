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
)

// buildImportsApp wires the imports module. now is the readers' clock (a running import idle past
// importlog.StaleAfter reads stopped) and the ledger and inbox steps' clock. The inbox retry lands
// through the per-row kinds' handlers, built after this app: withInboxRetry adds it.
func buildImportsApp(pool *pgxpool.Pool, now func() time.Time) importsapp.Application {
	tx := pg.NewTransactor(pool)
	log := importsadapters.NewImportLogRepository(pool, tx)
	keys := importsadapters.NewSourceKeyLedger(pool, tx)
	rows := importsadapters.NewInboxRepository(pool, tx)
	return importsapp.Application{
		Commands: importsapp.Commands{
			RecordChunk: importscommand.NewRecordChunkHandler(tx, log, log),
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
// to each module's app builder: the imports module's ledger and the per-company bulk import budget. A
// zero importDeps (a fixture that imports nothing) leaves the kinds unwired.
type importDeps struct {
	Ledger bulkimport.Ledger
	Budget bulkimport.Limiter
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
