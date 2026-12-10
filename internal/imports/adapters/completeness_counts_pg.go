// completeness_counts_pg.go — the Imports side of GET /data-completeness (workbook importer Task 12):
// how many rows of each import kind wait open in the company's import inbox, as
// [completeness.ToFixCounter].

package adapters

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/imports/adapters/db"
)

// ToFixCounts is the pgx/sqlc-backed [completeness.ToFixCounter] over the import inbox.
type ToFixCounts struct{ rows *InboxRepository }

var _ completeness.ToFixCounter = ToFixCounts{}

// NewToFixCounts wires the counter.
func NewToFixCounts(pool *pgxpool.Pool, tx *pg.Transactor) ToFixCounts {
	return ToFixCounts{rows: NewInboxRepository(pool, tx)}
}

// ToFix satisfies [completeness.ToFixCounter]: the open inbox rows per import kind, every kind the
// inbox holds (opening_bills included); a kind with none is absent. One grouped statement.
func (c ToFixCounts) ToFix(ctx context.Context, tenantID tenancy.ID) (map[string]int64, error) {
	tid, err := pgconv.ParseUUID("tenant id", string(tenantID))
	if err != nil {
		return nil, fmt.Errorf("imports completeness: %w", err)
	}
	out := map[string]int64{}
	err = c.rows.runInTx(ctx, tenant.ID(string(tenantID)), func(ctx context.Context, q *db.Queries) error {
		rows, qerr := q.CountOpenInboxRowsByKind(ctx, tid)
		for _, r := range rows {
			out[r.Kind] = r.Rows
		}
		return qerr
	})
	if err != nil {
		return nil, fmt.Errorf("imports completeness: open inbox rows: %w", err)
	}
	return out, nil
}
