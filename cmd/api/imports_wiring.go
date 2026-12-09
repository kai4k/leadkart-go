// imports_wiring.go — the composition root of the imports module (the import log, ADR 0080; the
// source-key ledger and the Import inbox, ADR 0081): its repositories and the handlers built on them.
// The API serves the reads and, through bridges.ImportLedger, the per-row kinds' ledger steps; the
// worker records the chunks.
package main

import (
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	importsadapters "github.com/leadkart/leadkart-go/internal/imports/adapters"
	importsapp "github.com/leadkart/leadkart-go/internal/imports/app"
	importscommand "github.com/leadkart/leadkart-go/internal/imports/app/command"
	importsquery "github.com/leadkart/leadkart-go/internal/imports/app/query"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
)

// buildImportsApp wires the imports module. now is the readers' clock (a running import idle past
// importlog.StaleAfter reads stopped) and the ledger steps' clock.
func buildImportsApp(pool *pgxpool.Pool, now func() time.Time) importsapp.Application {
	tx := pg.NewTransactor(pool)
	log := importsadapters.NewImportLogRepository(pool, tx)
	keys := importsadapters.NewSourceKeyLedger(pool, tx)
	rows := importsadapters.NewInboxRepository(pool, tx)
	return importsapp.Application{
		Commands: importsapp.Commands{
			RecordChunk: importscommand.NewRecordChunkHandler(tx, log, log),
			ClaimKeys:   importscommand.NewClaimKeysHandler(keys, rows, now),
			HoldRows:    importscommand.NewHoldRowsHandler(rows, now, func() inbox.ID { return inbox.ID(ids.NewV7().String()) }),
		},
		Queries: importsapp.Queries{
			ListImports: importsquery.NewListImportsHandler(log, now),
			GetImport:   importsquery.NewGetImportHandler(log, now),
			KnownKeys:   importsquery.NewKnownKeysHandler(keys),
		},
	}
}
