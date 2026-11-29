//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; seeding is a bounded loop of short statements.
// arch-test:sql-contract — the Home reads of inventory (home_facts.sql), run on real Postgres under RLS.
// arch-test:parallel-safe — every test mints a FRESH tenant and the tables are RLS-scoped; the plan
//   gate is serial (it changes the shared statistics) and so runs before the parallel ones.
// arch-test:raw-sql-justified — the plan gate seeds a realistic company in bulk as the schema owner
//   (set-based SQL) and gathers its statistics as the owner does.

package adapters_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// seedStock persists a product and one batch per (expiry, on hand, quarantined) and returns the product id.
type stockSeed struct {
	expiry      time.Time
	onHand      int64
	quarantined int64
}

func seedProductWithBatches(t *testing.T, tid tenant.ID, sku string, reorder, threshold int, seeds ...stockSeed) (product.ID, []string) {
	t.Helper()
	p := repoFixture(t)
	ctx := tenantCtx(t, tid)
	tx := pg.NewTransactor(p)
	actor := membership.ID(ids.NewV7().String())
	prod, err := product.New(product.ID(ids.NewV7().String()), tid, actor, product.Spec{
		SKU: sku, Name: "Product " + sku, DosageForm: "Tablet", PackSize: "10", HSNCode: "3004", GSTRateBps: 1200,
		ReorderLevel: reorder, ExpiryAlertThresholdDays: threshold,
	}, fixedNow)
	require.NoError(t, err)
	require.NoError(t, adapters.NewProductRepository(p, tx).Add(ctx, prod))
	var batchIDs []string
	for i, s := range seeds {
		b, berr := batch.New(batch.ID(ids.NewV7().String()), prod.ID(), tid, actor, batch.Spec{
			BatchNumber: fmt.Sprintf("%s-%d", sku, i), ManufactureDate: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), ExpiryDate: s.expiry,
			ManufacturerName: "Acme", ManufacturingLicenceNumber: "ML-1", MRPPaise: 100, PurchasePricePaise: 50,
		}, fixedNow)
		require.NoError(t, berr)
		require.NoError(t, adapters.NewBatchRepository(p, tx).Add(ctx, b))
		batchIDs = append(batchIDs, b.ID().String())
		conn, aerr := p.Acquire(t.Context())
		require.NoError(t, aerr)
		rlstest.SetSessionTenantPersistent(t, t.Context(), conn.Conn(), tid.String())
		_, xerr := conn.Exec(t.Context(), `UPDATE inventory.batches SET quantity_on_hand = $2, quantity_quarantined = $3 WHERE id = $1`, b.ID().String(), s.onHand, s.quarantined)
		conn.Release()
		require.NoError(t, xerr)
	}
	return prod.ID(), batchIDs
}

func TestHomeFacts_StockAlerts_CountPerKind_AndNameTheFirstFew(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	facts := adapters.NewHomeFacts(pool, pg.NewTransactor(pool))
	tid, other := seedTenant(t, pool), seedTenant(t, pool)
	today := time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC)

	pa, batches := seedProductWithBatches(t, tid, "AZEE", 0, 90,
		stockSeed{expiry: expiry.MonthEnd(2026, time.October), onHand: 10},                  // expired, units not set apart
		stockSeed{expiry: expiry.MonthEnd(2027, time.January), onHand: 5},                   // expiring within 90 days
		stockSeed{expiry: expiry.MonthEnd(2027, time.June), onHand: 5},                      // far
		stockSeed{expiry: expiry.MonthEnd(2026, time.September), onHand: 0},                 // expired but nothing left
		stockSeed{expiry: expiry.MonthEnd(2026, time.October), onHand: 20, quarantined: 20}, // all set apart: held, not expired stock
	)
	pb, _ := seedProductWithBatches(t, tid, "LOW", 50, 90, stockSeed{expiry: expiry.MonthEnd(2028, time.June), onHand: 10})
	seedProductWithBatches(t, other, "THEIRS", 0, 90, stockSeed{expiry: expiry.MonthEnd(2026, time.October), onHand: 99})

	got, err := facts.StockAlerts(t.Context(), tenancy.ID(tid), today, 3)
	require.NoError(t, err)
	require.Equal(t, map[string]int64{
		homefacts.AlertBatchExpired: 1, homefacts.AlertBatchExpiring: 1, homefacts.AlertLowStock: 1, homefacts.AlertBatchHeld: 1,
	}, got.Totals)
	byKind := map[string]homefacts.StockAlert{}
	for _, a := range got.Items {
		byKind[a.Kind] = a
	}
	require.Len(t, got.Items, 4)
	require.Equal(t, batches[0], byKind[homefacts.AlertBatchExpired].BatchID)
	require.EqualValues(t, 10, byKind[homefacts.AlertBatchExpired].Quantity)
	require.Equal(t, batches[1], byKind[homefacts.AlertBatchExpiring].BatchID)
	require.Equal(t, expiry.MonthEnd(2027, time.January), byKind[homefacts.AlertBatchExpiring].Expiry)
	require.Equal(t, batches[4], byKind[homefacts.AlertBatchHeld].BatchID)
	require.EqualValues(t, 20, byKind[homefacts.AlertBatchHeld].Quantity)
	low := byKind[homefacts.AlertLowStock]
	require.Equal(t, pb.String(), low.ProductID)
	require.EqualValues(t, 10, low.Quantity)
	require.EqualValues(t, 50, low.ReorderLevel)

	names, err := facts.ProductNames(t.Context(), tenancy.ID(tid), []string{pa.String(), pb.String(), ids.NewV7().String()})
	require.NoError(t, err)
	require.Equal(t, map[string]string{pa.String(): "Product AZEE", pb.String(): "Product LOW"}, names)
}

// The statements as the application runs them, under RLS, custom and generic plans: the
// stocked-batch expiry walk and the held walk read their own partial indexes.
// seedRealisticStock fills a company's catalogue the way a real one looks: 300 products (one in ten
// with a reorder level) with 20 batches each over three years of receipts, most of them sold out,
// a few held, beside twenty other companies of 100 products, as the schema owner, and gathers the
// planner statistics as the owner does (the application role does not own the tables, and
// PostgreSQL then skips its ANALYZE with only a warning). The rows go away with the test. It
// returns five of the company's products, the names a Home row asks for.
func seedRealisticStock(t *testing.T, tid string) []string {
	t.Helper()
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	companies := `(SELECT $1::uuid AS id, 300 AS n UNION ALL SELECT md5('io' || k)::uuid, 100 FROM generate_series(1, 20) k)`
	for _, stmt := range []string{
		`SET session_replication_role = replica`, // no foreign keys: the rows are the statistics, not the graph
		`INSERT INTO inventory.products (id, tenant_id, sku, name, dosage_form, pack_size, hsn_code, gst_rate_bps, reorder_level, created_at, updated_at)
		 SELECT md5('ip' || c.id || g)::uuid, c.id, 'SKU-' || g, 'Product ' || g, 'Tablet', '10', '3004', 1200,
		        CASE WHEN g % 10 = 0 THEN 500 ELSE 0 END, timestamptz '2024-01-01', timestamptz '2024-01-01'
		 FROM ` + companies + ` c CROSS JOIN LATERAL generate_series(1, c.n) g`,
		`INSERT INTO inventory.batches (id, product_id, tenant_id, batch_number, manufacture_date, expiry_date, manufacturer_name,
		                                manufacturing_licence_number, mrp_paise, purchase_price_paise, quantity_on_hand, quantity_quarantined, created_at, updated_at)
		 SELECT gen_random_uuid(), md5('ip' || c.id || g)::uuid, c.id, 'B' || g || '-' || k, date '2024-01-01' + k * 50,
		        (date_trunc('month', date '2025-06-01' + k * 50 + (g % 40)) + interval '1 month - 1 day')::date, 'Acme', 'ML-1', 1000, 500,
		        CASE WHEN k > 17 THEN 50 ELSE 0 END, CASE WHEN k = 20 AND g % 25 = 0 THEN 10 ELSE 0 END,
		        timestamptz '2024-01-01', timestamptz '2024-01-01'
		 FROM ` + companies + ` c CROSS JOIN LATERAL generate_series(1, c.n) g CROSS JOIN generate_series(1, 20) k`,
	} {
		var args []any
		if strings.Contains(stmt, "$1") {
			args = append(args, tid)
		}
		_, err = owner.Exec(ctx, stmt, args...)
		require.NoError(t, err, stmt)
	}
	t.Cleanup(func() {
		done := context.WithoutCancel(ctx)
		for _, table := range []string{"inventory.batches", "inventory.products"} {
			_, _ = owner.Exec(done, `DELETE FROM `+table+` WHERE tenant_id = $1::uuid OR tenant_id IN (SELECT md5('io' || k)::uuid FROM generate_series(1, 20) k)`, tid)
		}
	})
	for _, table := range []string{"inventory.products", "inventory.batches"} {
		_, err = owner.Exec(ctx, "ANALYZE "+table)
		require.NoError(t, err)
	}
	rows, err := owner.Query(ctx, `SELECT md5('ip' || $1::uuid || g)::uuid::text FROM generate_series(1, 5) g`, tid)
	require.NoError(t, err)
	products, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	return products
}

// The Home statements as the application runs them, under RLS, planned custom and generic on a
// realistic company (review RG1-I4): each is served by its own index exactly, no `enable_*` switch
// is set, and a sequential scan fails. The expiry and held lists walk their partial indexes of the
// LIVE stock (migration 20261126100017), never every batch ever received; low stock reads the
// products that carry a reorder level; the names are one primary-key probe per asked product.
func TestHomeFacts_Statements_UseTheirOwnIndex(t *testing.T) {
	pool := repoFixture(t)
	tid := ids.NewV7().String()
	products := seedRealisticStock(t, tid)
	conn, err := pool.Acquire(t.Context())
	require.NoError(t, err)
	defer conn.Release()
	rlstest.SetSessionTenantPersistent(t, t.Context(), conn.Conn(), tid)

	named := map[string]any{
		"tenant_id": tid, "today": time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC),
		"horizon": time.Date(2027, 11, 24, 0, 0, 0, 0, time.UTC), "min_sellable": time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC),
		"per_kind": int32(3), "ids": products,
	}
	// The held list reads the held batches only, through one of the two partial indexes over exactly
	// those rows (idx_batches_tenant_held for this list, idx_batches_tenant_quarantined for the C-7
	// product filter): the planner breaks that tie either way from one ANALYZE to the next, and both
	// read only the held rows. Low stock is driven by the products that carry a reorder level
	// (idx_products_tenant_reorder_enabled) and reads each one's batches by its product id (the
	// probe's index differs between the plans; its key must be the product). A product name is one
	// probe of either unique key on the product id.
	held := []string{"idx_batches_tenant_held", "idx_batches_tenant_quarantined"}
	productKeys := []string{"products_pkey", "uq_products_id_tenant"}
	for _, g := range []struct {
		name      string
		indexes   []string
		condition string   // an index condition the plan must carry, both modes
		oneOf     []string // at least one of these indexes
	}{
		{name: "HomeStockExpiry", indexes: []string{"idx_batches_tenant_expiry_stocked"}},
		{name: "HomeStockHeld", oneOf: held},
		{name: "HomeStockLow", indexes: []string{"idx_products_tenant_reorder_enabled"}, condition: `(product_id = p.id)`},
		{name: "HomeProductNames", oneOf: productKeys},
	} {
		// arch-test:serial — the cases share one seeded company and one connection.
		t.Run(g.name, func(t *testing.T) {
			st := pgtest.ShippedStatement(t, "sql/home_facts.sql", g.name)
			for mode, plan := range map[string]func(pgx.Tx) (string, error){
				"custom":  func(tx pgx.Tx) (string, error) { return st.Plan(t.Context(), tx, st.Args(nil, named)...) },
				"generic": func(tx pgx.Tx) (string, error) { return st.GenericPlan(t.Context(), tx, st.Args(nil, named)...) },
			} {
				tx, berr := conn.Begin(t.Context())
				require.NoError(t, berr)
				got, perr := plan(tx)
				require.NoError(t, tx.Rollback(t.Context()))
				require.NoError(t, perr)
				for _, index := range g.indexes {
					require.Contains(t, got, `"Index Name": "`+index+`"`, "%s (%s) does not use %s:\n%s", g.name, mode, index, got)
				}
				if g.condition != "" {
					require.Contains(t, got, g.condition, "%s (%s) does not read the batches by product:\n%s", g.name, mode, got)
				}
				if g.oneOf != nil {
					require.True(t, strings.Contains(got, `"Index Name": "`+g.oneOf[0]+`"`) || strings.Contains(got, `"Index Name": "`+g.oneOf[1]+`"`),
						"%s (%s) uses neither %v:\n%s", g.name, mode, g.oneOf, got)
				}
				require.False(t, strings.Contains(got, `"Node Type": "Seq Scan"`), "%s (%s) seq-scans:\n%s", g.name, mode, got)
			}
		})
	}
}
