// completeness_counts_pg.go — the Purchase side of GET /data-completeness (workbook importer Task 12):
// how many of the company's suppliers miss each licence their kind needs, and how many of its open opening
// payables are bills without a number, as the Home's CompletenessCounter ports.

package adapters

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters/db"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// CompletenessCounts is the pgx/sqlc-backed answer to the Home's CompletenessCounter port of suppliers.
type CompletenessCounts struct{ r *Reader }

// NewCompletenessCounts wires the counter.
func NewCompletenessCounts(pool *pgxpool.Pool, tx *pg.Transactor) CompletenessCounts {
	return CompletenessCounts{r: NewReader(pool, tx)}
}

// Counts satisfies the Home's CompletenessCounter port: the company's active suppliers, in the order of their gap
// fields (supplier.GapFields). One aggregate statement in a tenant transaction.
func (c CompletenessCounts) Counts(ctx context.Context, tenantID tenancy.ID) ([]completeness.Total, []completeness.Count, error) {
	tid, err := uuid.Parse(string(tenantID))
	if err != nil {
		return nil, nil, fmt.Errorf("purchase completeness: parse tenant id: %w", err)
	}
	var row db.CompletenessSupplierCountsRow
	err = c.r.read(ctx, tenant.ID(string(tenantID)), func(q *db.Queries) error {
		var qerr error
		row, qerr = q.CompletenessSupplierCounts(ctx, pgconv.PgUUID(tid))
		return qerr
	})
	if err != nil {
		return nil, nil, fmt.Errorf("purchase completeness: suppliers: %w", err)
	}
	return []completeness.Total{{Kind: completeness.KindSupplier, Records: row.Records, Incomplete: row.Incomplete}},
		[]completeness.Count{
			{Kind: completeness.KindSupplier, Field: supplier.FieldState, Records: row.State},
			{Kind: completeness.KindSupplier, Field: supplier.FieldDrugLicence, Records: row.DrugLicence},
			{Kind: completeness.KindSupplier, Field: supplier.FieldMfgLicence, Records: row.MfgLicence},
		}, nil
}

// OpeningPayableCompletenessCounts is the pgx/sqlc-backed answer to the Home's CompletenessCounter port of
// the opening payables (lane OA round 1): its own counter, so the Home answers the kind after the customers'
// opening receivables.
type OpeningPayableCompletenessCounts struct{ r *Reader }

// NewOpeningPayableCompletenessCounts wires the counter.
func NewOpeningPayableCompletenessCounts(pool *pgxpool.Pool, tx *pg.Transactor) OpeningPayableCompletenessCounts {
	return OpeningPayableCompletenessCounts{r: NewReader(pool, tx)}
}

// Counts satisfies the Home's CompletenessCounter port: the company's open opening payables (the opening rows
// the payables list shows) and the bills among them without a number. One aggregate statement in a tenant
// transaction.
func (c OpeningPayableCompletenessCounts) Counts(ctx context.Context, tenantID tenancy.ID) ([]completeness.Total, []completeness.Count, error) {
	tid, err := uuid.Parse(string(tenantID))
	if err != nil {
		return nil, nil, fmt.Errorf("purchase completeness: parse tenant id: %w", err)
	}
	var row db.CompletenessOpeningPayableCountsRow
	err = c.r.read(ctx, tenant.ID(string(tenantID)), func(q *db.Queries) error {
		var qerr error
		row, qerr = q.CompletenessOpeningPayableCounts(ctx, pgconv.PgUUID(tid))
		return qerr
	})
	if err != nil {
		return nil, nil, fmt.Errorf("purchase completeness: opening payables: %w", err)
	}
	return []completeness.Total{{Kind: completeness.KindOpeningPayable, Records: row.Records, Incomplete: row.Incomplete}},
		[]completeness.Count{{Kind: completeness.KindOpeningPayable, Field: openingpayable.FieldBillNumber, Records: row.Incomplete}}, nil
}
