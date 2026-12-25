// Package service builds the Imports module (the import log, ADR 0080, and the Import inbox, ADR
// 0081): what the hosts run and what the component test drives (ADR 0062). It asks nothing of a
// neighbour: the per-row kinds' modules reach it through their published chunk events.
package service

import (
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/imports/adapters"
	"github.com/leadkart/leadkart-go/internal/imports/app"
	"github.com/leadkart/leadkart-go/internal/imports/app/command"
	"github.com/leadkart/leadkart-go/internal/imports/app/query"
)

// NewApplication wires the Imports application the API serves: the reads and the row edit and
// dismissal. The readers take the clock (a running import idle past importlog.StaleAfter reads
// stopped) and the inbox steps use it too.
func NewApplication(pool *pgxpool.Pool, tx *pg.Transactor, now func() time.Time) app.Application {
	log := adapters.NewImportLogRepository(pool, tx)
	rows := adapters.NewInboxRepository(pool, tx)
	return app.Application{
		Commands: app.Commands{
			DismissRow: command.NewDismissRowHandler(tx, rows, now),
			EditRow:    command.NewEditRowHandler(rows, now),
		},
		Queries: app.Queries{
			ListImports: query.NewListImportsHandler(log, now),
			GetImport:   query.NewGetImportHandler(log, now),
			ListInbox:   query.NewListInboxHandler(rows),
			GetInboxRow: query.NewGetInboxRowHandler(rows),
			GetHeldRow:  query.NewGetHeldRowHandler(rows),
		},
	}
}
