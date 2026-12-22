//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; seeding is a bounded loop of short statements.
// arch-test:sql-contract — the Home reads of inventory (home_facts.sql), run on real Postgres under RLS.
// arch-test:parallel-safe — every test mints a FRESH tenant and the tables are RLS-scoped; the plan
//   gate is serial (it changes the shared statistics) and so runs before the parallel ones.
// arch-test:raw-sql-reason — the plan gate seeds a realistic company in bulk as the schema owner
//   (set-based SQL) and gathers its statistics as the owner does.

package adapters_test

import (
	"fmt"
	"slices"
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
		SKU: sku, Name: "Product " + sku, DosageForm: "Tablet", PackSize: "10", HSNCode: "3004", GSTRateBps: 500,
		ReorderLevel: reorder, ExpiryAlertThresholdDays: threshold,
	}, fixedNow)
	require.NoError(t, err)
	require.NoError(t, adapters.NewProductRepository(p, tx).Add(ctx, prod))
	var batchIDs []string
	batches := adapters.NewBatchRepository(p, tx)
	for i, s := range seeds {
		b, berr := batch.New(batch.ID(ids.NewV7().String()), prod.ID(), tid, actor, batch.Spec{
			BatchNumber: fmt.Sprintf("%s-%d", sku, i), ManufactureDate: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), ExpiryDate: s.expiry,
			ManufacturerName: "Acme", ManufacturingLicenceNumber: "ML-1", MRPPaise: 100, PurchasePricePaise: 50,
		}, fixedNow)
		require.NoError(t, berr)
		require.NoError(t, batches.Add(ctx, b))
		batchIDs = append(batchIDs, b.ID().String())
		// The quantities go in through the movements the app applies (the insert writes on-hand only).
		if s.onHand > 0 || s.quarantined > 0 {
			require.NoError(t, batches.UpdateByID(ctx, tid, b.ID(), func(b *batch.Batch) (bool, error) {
				if s.onHand > 0 {
					if err := b.ApplyMovement(batch.MovementAdjustment, s.onHand, fixedNow, fixedNow); err != nil {
						return false, err
					}
				}
				if s.quarantined > 0 {
					if err := b.ApplyMovement(batch.MovementQuarantine, s.quarantined, fixedNow, fixedNow); err != nil {
						return false, err
					}
				}
				return true, nil
			}))
		}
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

// seedRealisticStock fills a company's catalogue the way a real one looks: 300 products (one in ten
// with a reorder level) with 20 batches each over three years of receipts, most of them sold out, one
// product in five still holding a few units of older receipts (some expired, some inside the alert
// threshold), a few held, beside twenty other companies of 100 products and a long tail of 5,000
// one-product companies (pgtest.SeedTail, one batch each: sign-ups that never got past a first product), as
// the schema owner, and gathers the planner statistics as the owner does (the application role does
// not own the tables, and PostgreSQL then skips its ANALYZE with only a warning). The tail is what
// flips a company-led read: the planner prices "tenant_id = <a parameter or an outer column>" at
// 1 / n_distinct(tenant_id) of the table, here ~1.5 products and ~10 batches, never the company's 300
// and 6,000, so a company-led index looks as cheap as a key (with a tail of 200 three-product companies
// a product probe that also fixed the company still held its key; with this one it walked
// idx_products_tenant_created_keyset). The companies are md5('io' || 0..5020), the company the gate
// reads is md5('io0'); the rows, their pages and their statistics go back with the test (seedOwner, one
// give-back). It returns the company and five of its products, the names a Home row asks for.
func seedRealisticStock(t *testing.T) (string, []string) {
	t.Helper()
	ctx := t.Context()
	owner := seedOwner(t, "io", 5021, "inventory.batches", "inventory.products")
	companies := `(SELECT md5('io' || k)::uuid AS id, CASE WHEN k = 0 THEN 300 ELSE 100 END AS n FROM generate_series(0, 20) k)`
	for _, stmt := range []string{
		`INSERT INTO inventory.products (id, tenant_id, sku, name, dosage_form, pack_size, hsn_code, gst_rate_bps, reorder_level, created_at, updated_at, created_by_membership_id)
		 SELECT md5('ip' || c.id || g)::uuid, c.id, 'SKU-' || g, 'Product ' || g, 'Tablet', '10', '3004', 500,
		        CASE WHEN g % 10 = 0 THEN 500 ELSE 0 END, timestamptz '2024-01-01', timestamptz '2024-01-01', gen_random_uuid()
		 FROM ` + companies + ` c CROSS JOIN LATERAL generate_series(1, c.n) g`,
		`INSERT INTO inventory.batches (id, product_id, tenant_id, batch_number, manufacture_date, expiry_date, manufacturer_name,
		                                manufacturing_licence_number, mrp_paise, purchase_price_paise, quantity_on_hand, quantity_quarantined, created_at, updated_at, created_by_membership_id)
		 SELECT gen_random_uuid(), md5('ip' || c.id || g)::uuid, c.id, 'B' || g || '-' || k, date '2024-01-01' + k * 50,
		        (date_trunc('month', date '2025-06-01' + k * 50 + (g % 40)) + interval '1 month - 1 day')::date, 'Acme', 'ML-1', 1000, 500,
		        CASE WHEN k > 17 THEN 50 WHEN k >= 10 AND g % 5 = 0 THEN 5 ELSE 0 END, CASE WHEN k = 20 AND g % 25 = 0 THEN 10 ELSE 0 END,
		        timestamptz '2024-01-01', timestamptz '2024-01-01', gen_random_uuid()
		 FROM ` + companies + ` c CROSS JOIN LATERAL generate_series(1, c.n) g CROSS JOIN generate_series(1, 20) k`,
	} {
		_, err := owner.Exec(ctx, stmt)
		require.NoError(t, err, stmt)
	}
	pgtest.SeedTail(t, owner, pgtest.Tail{Seed: "io", From: 21, To: 5020, Each: 1, Like: pgtest.Company("io", 0)}, "inventory.products", "inventory.batches")
	sharedPG.Analyze(t, "inventory.products", "inventory.batches")
	var tid string
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('io0')::uuid::text`).Scan(&tid))
	rows, err := owner.Query(ctx, `SELECT md5('ip' || $1::uuid || g)::uuid::text FROM generate_series(1, 5) g`, tid)
	require.NoError(t, err)
	products, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	return tid, products
}

// The Home statements as the application runs them, under RLS, planned custom and generic on a
// realistic company beside a long tail of small ones (review RG1-I4; seedRealisticStock): each reads
// exactly its own indexes, no `enable_*` switch is set, and a sequential scan fails. The expiry and held
// lists are driven by their partial indexes of the LIVE stock (migration 20261126100017), never every
// batch ever received, and name each row's product by one unique-key probe (pgtest.RequireProbes: the
// key is a property, products_pkey and uq_products_id_tenant tie on B-tree height), never a read of the
// company's catalogue; low stock is driven by the products that carry a reorder level and reads each
// one's batches by its product id alone; the names are one key probe per asked product. Under the tail a
// generic plan once led the expiry list from the company's products and ANDed each one's batches with
// the company's whole stocked range (and low stock each product's batches likewise): an index name the
// plan merely contains proves nothing, so every index a plan reads is accounted for, the driving index
// is read with the company fixed (never a walk of every company's rows with the company as a filter),
// and a Sort appears only where the statement needs one.
func TestHomeFacts_Statements_UseTheirOwnIndex(t *testing.T) {
	pool := repoFixture(t)
	tid, products := seedRealisticStock(t)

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
	// probe's index differs between the plans; its key must be the product, never the company).
	held := []string{"idx_batches_tenant_held", "idx_batches_tenant_quarantined"}
	byProduct := []string{"idx_batches_product", "uq_batches_product_number"}
	productKeys := pgtest.UniqueKeysWith(t, pool, "inventory.products", "id")
	for _, g := range []struct {
		name      string
		probes    bool     // every products read is a unique-key probe (and the keys are not listed below)
		indexes   []string // each of these indexes
		oneOf     []string // at least one of these indexes
		company   []string // the driving indexes: each read of one has the company fixed in its Index Cond
		condition string   // an index condition the plan must carry, both modes
		sorts     string   // why the statement may sort ("": it never needs to)
		ordered   string   // a Sort is allowed unless this index is read in order (an Index Scan): its order is the ORDER BY
	}{
		{name: "HomeStockExpiry", probes: true, indexes: []string{"idx_batches_tenant_expiry_stocked"}, company: []string{"idx_batches_tenant_expiry_stocked"},
			sorts: "the window partitions by a kind computed per row, so no index is in its order"},
		{name: "HomeStockHeld", probes: true, oneOf: held, company: held, ordered: "idx_batches_tenant_held"},
		{name: "HomeStockLow", indexes: []string{"idx_products_tenant_reorder_enabled"}, oneOf: byProduct, company: []string{"idx_products_tenant_reorder_enabled"},
			condition: `(product_id = p.id)`, sorts: "it groups the products and orders them by their summed stock"},
		{name: "HomeProductNames", probes: true},
	} {
		// arch-test:serial — the cases share one seeded company.
		t.Run(g.name, func(t *testing.T) {
			st := pgtest.ShippedStatement(t, "sql/home_facts.sql", g.name)
			for mode, plan := range map[string]func(pgx.Tx) (string, error){
				"custom":  func(tx pgx.Tx) (string, error) { return st.Plan(t.Context(), tx, st.Args(t, nil, named)...) },
				"generic": func(tx pgx.Tx) (string, error) { return st.GenericPlan(t.Context(), tx, st.Args(t, nil, named)...) },
			} {
				tx, berr := pool.Begin(t.Context())
				require.NoError(t, berr)
				rlstest.SetSessionTenant(t, t.Context(), tx, tid)
				got, perr := plan(tx)
				require.NoError(t, tx.Rollback(t.Context()))
				require.NoError(t, perr)
				read := pgtest.IndexNames(got)
				if g.probes {
					productKeys.RequireProbes(t, got, g.name+" ("+mode+")")
					read = slices.DeleteFunc(read, func(name string) bool {
						_, key := productKeys.Indexes[name]
						return key
					})
				}
				for _, index := range g.indexes {
					require.Contains(t, read, index, "%s (%s) does not use %s:\n%s", g.name, mode, index, got)
				}
				if g.oneOf != nil {
					require.True(t, slices.ContainsFunc(g.oneOf, func(index string) bool { return slices.Contains(read, index) }),
						"%s (%s) uses none of %v:\n%s", g.name, mode, g.oneOf, got)
				}
				for _, index := range read {
					require.True(t, slices.Contains(g.indexes, index) || slices.Contains(g.oneOf, index),
						"%s (%s) reads %s, not its own indexes:\n%s", g.name, mode, index, got)
				}
				if g.condition != "" {
					require.Contains(t, got, g.condition, "%s (%s) does not read the batches by product:\n%s", g.name, mode, got)
				}
				sorted, inOrder := false, false
				pgtest.ParsePlan(t, got).Walk(func(n pgtest.PlanNode) {
					if slices.Contains(g.company, n.IndexName) {
						require.Regexp(t, `\btenant_id = `, n.IndexCond, "%s (%s) reads %s without the company fixed:\n%s", g.name, mode, n.IndexName, got)
					}
					sorted = sorted || n.NodeType == "Sort" || n.NodeType == "Incremental Sort"
					inOrder = inOrder || (g.ordered != "" && n.NodeType == "Index Scan" && n.IndexName == g.ordered)
				})
				if g.sorts == "" && (g.ordered == "" || inOrder) {
					require.False(t, sorted, "%s (%s) sorts, and nothing it reads needs one:\n%s", g.name, mode, got)
				}
				require.NotContains(t, got, `"Node Type": "Seq Scan"`, "%s (%s) seq-scans:\n%s", g.name, mode, got)
			}
		})
	}
}
