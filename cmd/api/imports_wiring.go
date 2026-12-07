// imports_wiring.go — the composition root of the imports module (the import log, ADR 0080): its
// repository and the handlers built on it. The API serves the reads; the worker records the chunks.
package main

import (
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	importsadapters "github.com/leadkart/leadkart-go/internal/imports/adapters"
	importsapp "github.com/leadkart/leadkart-go/internal/imports/app"
	importscommand "github.com/leadkart/leadkart-go/internal/imports/app/command"
	importsquery "github.com/leadkart/leadkart-go/internal/imports/app/query"
)

// buildImportsApp wires the imports module. now is the readers' clock (a running import idle past
// importlog.StaleAfter reads stopped).
func buildImportsApp(pool *pgxpool.Pool, now func() time.Time) importsapp.Application {
	tx := pg.NewTransactor(pool)
	log := importsadapters.NewImportLogRepository(pool, tx)
	return importsapp.Application{
		Commands: importsapp.Commands{RecordChunk: importscommand.NewRecordChunkHandler(tx, log, log)},
		Queries: importsapp.Queries{
			ListImports: importsquery.NewListImportsHandler(log, now),
			GetImport:   importsquery.NewGetImportHandler(log, now),
		},
	}
}
