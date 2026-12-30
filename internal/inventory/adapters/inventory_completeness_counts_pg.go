// inventory_completeness_counts_pg.go — the Inventory side of GET /data-completeness (workbook importer Task 12):
// how many of the company's products and batches miss each field, as the Home's CompletenessCounter port. The
// company's schedule policy and two aggregate statements in one tenant transaction (one connection;
// RLS binds as well as the tenant_id predicate).

package adapters

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters/db"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// CompletenessCounts is the pgx/sqlc-backed answer to the Home's CompletenessCounter port of products and batches.
type CompletenessCounts struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewCompletenessCounts wires the counter.
func NewCompletenessCounts(pool *pgxpool.Pool, tx *pg.Transactor) *CompletenessCounts {
	return &CompletenessCounts{tx: tx, q: db.New(pool)}
}

// Counts satisfies the Home's CompletenessCounter port: the company's active products and the batches of them, in
// the order of their gap fields (product.GapFields, batch.GapFields). A missing drug schedule counts
// only while the company requires one (its commerce policy, as the product's own gaps).
func (c *CompletenessCounts) Counts(ctx context.Context, tenantID tenancy.ID) ([]completeness.Total, []completeness.Count, error) {
	tid, err := uuid.Parse(string(tenantID))
	if err != nil {
		return nil, nil, fmt.Errorf("inventory completeness: parse tenant id: %w", err)
	}
	var products db.CompletenessProductCountsRow
	var batches db.CompletenessBatchCountsRow
	err = c.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		q := c.q.WithTx(tx)
		pol, qerr := policyOn(ctx, q, tid)
		if qerr != nil {
			return fmt.Errorf("inventory completeness: policy: %w", qerr)
		}
		// policy-reads: drug_schedule.mode
		if products, qerr = q.CompletenessProductCounts(ctx, db.CompletenessProductCountsParams{
			TenantID: pgconv.PgUUID(tid), ScheduleRequired: pol.Policy.DrugSchedule.Mode == commercepolicy.DrugScheduleRequired,
		}); qerr != nil {
			return fmt.Errorf("inventory completeness: products: %w", qerr)
		}
		if batches, qerr = q.CompletenessBatchCounts(ctx, pgconv.PgUUID(tid)); qerr != nil {
			return fmt.Errorf("inventory completeness: batches: %w", qerr)
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	totals := []completeness.Total{
		{Kind: completeness.KindProduct, Records: products.Records, Incomplete: products.Incomplete},
		{Kind: completeness.KindBatch, Records: batches.Records, Incomplete: batches.Incomplete},
	}
	counts := []completeness.Count{
		{Kind: completeness.KindProduct, Field: product.FieldDosageForm, Records: products.DosageForm},
		{Kind: completeness.KindProduct, Field: product.FieldPackSize, Records: products.PackSize},
		{Kind: completeness.KindProduct, Field: product.FieldHSNCode, Records: products.HsnCode},
		{Kind: completeness.KindProduct, Field: product.FieldGSTRate, Records: products.GstRate},
		{Kind: completeness.KindProduct, Field: product.FieldDrugSchedule, Records: products.DrugSchedule},
		{Kind: completeness.KindBatch, Field: batch.FieldBatchNumber, Records: batches.BatchNumber},
		{Kind: completeness.KindBatch, Field: batch.FieldExpiryDate, Records: batches.ExpiryDate},
		{Kind: completeness.KindBatch, Field: batch.FieldMRP, Records: batches.Mrp},
		{Kind: completeness.KindBatch, Field: batch.FieldPurchasePrice, Records: batches.PurchasePrice},
		{Kind: completeness.KindBatch, Field: batch.FieldManufacturerName, Records: batches.ManufacturerName},
		{Kind: completeness.KindBatch, Field: batch.FieldManufacturingLicenceNumber, Records: batches.ManufacturingLicenceNumber},
		{Kind: completeness.KindBatch, Field: batch.FieldOpeningStock, Records: batches.OpeningStock},
	}
	return totals, counts, nil
}
