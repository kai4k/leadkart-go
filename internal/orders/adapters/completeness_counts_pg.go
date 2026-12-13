// completeness_counts_pg.go — the Orders side of GET /data-completeness (lane OA round 1): how many of the
// company's open opening receivables are bills imported without a number, as the Home's CompletenessCounter
// port.

package adapters

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
)

// CompletenessCounts is the pgx/sqlc-backed answer to the Home's CompletenessCounter port of opening
// receivables.
type CompletenessCounts struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewCompletenessCounts wires the counter.
func NewCompletenessCounts(pool *pgxpool.Pool, tx *pg.Transactor) CompletenessCounts {
	return CompletenessCounts{tx: tx, q: db.New(pool)}
}

// Counts satisfies the Home's CompletenessCounter port: the company's open opening receivables (the rows
// the receivables list shows) and the bills among them without a number. One aggregate statement in a
// tenant transaction.
func (c CompletenessCounts) Counts(ctx context.Context, tenantID tenancy.ID) ([]completeness.Total, []completeness.Count, error) {
	tid, err := parseTenantUUID(tenant.ID(string(tenantID)))
	if err != nil {
		return nil, nil, fmt.Errorf("orders completeness: %w", err)
	}
	var row db.CompletenessOpeningReceivableCountsRow
	err = c.tx.JoinTxPgxTenant(ctx, string(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		var qerr error
		row, qerr = c.q.WithTx(tx).CompletenessOpeningReceivableCounts(ctx, tid)
		return qerr
	})
	if err != nil {
		return nil, nil, fmt.Errorf("orders completeness: opening receivables: %w", err)
	}
	return []completeness.Total{{Kind: completeness.KindOpeningReceivable, Records: row.Records, Incomplete: row.Incomplete}},
		[]completeness.Count{{Kind: completeness.KindOpeningReceivable, Field: openingreceivable.FieldBillNumber, Records: row.Incomplete}}, nil
}
