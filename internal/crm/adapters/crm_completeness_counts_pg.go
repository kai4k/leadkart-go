// crm_completeness_counts_pg.go — the CRM side of GET /data-completeness (workbook importer Task 12): how
// many of the company's customers miss each field, as the Home's CompletenessCounter port.

package adapters

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// CompletenessCounts is the pgx/sqlc-backed answer to the Home's CompletenessCounter port of customers.
type CompletenessCounts struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewCompletenessCounts wires the counter.
func NewCompletenessCounts(pool *pgxpool.Pool, tx *pg.Transactor) *CompletenessCounts {
	return &CompletenessCounts{tx: tx, q: db.New(pool)}
}

// Counts satisfies the Home's CompletenessCounter port: the company's customers (leads at stage converted), in the
// order of their gap fields (crmlead.GapFields). One aggregate statement in a tenant transaction.
func (c *CompletenessCounts) Counts(ctx context.Context, tenantID tenancy.ID) ([]completeness.Total, []completeness.Count, error) {
	tid, err := uuid.Parse(string(tenantID))
	if err != nil {
		return nil, nil, fmt.Errorf("crm completeness: parse tenant id: %w", err)
	}
	var row db.CompletenessCustomerCountsRow
	err = c.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		var qerr error
		row, qerr = c.q.WithTx(tx).CompletenessCustomerCounts(ctx, pgconv.PgUUID(tid))
		return qerr
	})
	if err != nil {
		return nil, nil, fmt.Errorf("crm completeness: customers: %w", err)
	}
	return []completeness.Total{{Kind: completeness.KindCustomer, Records: row.Records, Incomplete: row.Incomplete}},
		[]completeness.Count{
			{Kind: completeness.KindCustomer, Field: crmlead.FieldPhone, Records: row.Phone},
			{Kind: completeness.KindCustomer, Field: crmlead.FieldPincode, Records: row.Pincode},
			{Kind: completeness.KindCustomer, Field: crmlead.FieldAddress, Records: row.Address},
			{Kind: completeness.KindCustomer, Field: crmlead.FieldStateCode, Records: row.StateCode},
			{Kind: completeness.KindCustomer, Field: crmlead.FieldOwner, Records: row.Owner},
		}, nil
}
