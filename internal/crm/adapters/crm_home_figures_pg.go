// crm_home_figures_pg.go — the CRM side of the Home summary (web contract A-1): the caller's own
// reminders (the Home's ReminderReader port, home_reminders_pg.go). The Home names its customer leads
// through the shared lead directory ([LeadDirectory], the Home's ContactReader port), the one batched
// contact read Orders and Dispatch use too (RG2-M8).

package adapters

import (
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
)

// HomeFacts is the pgx/sqlc-backed CRM reader of the Home.
type HomeFacts struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewHomeFacts wires the reader.
func NewHomeFacts(pool *pgxpool.Pool, tx *pg.Transactor) *HomeFacts {
	return &HomeFacts{tx: tx, q: db.New(pool)}
}
