//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-reason — the plan gate seeds thousands of rows in a few statements as the schema
// owner and plans the SHIPPED statement text (read out of the sqlc file); the repositories insert one
// aggregate at a time.

package adapters_test

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// TestProductPrices_TheLowestMRPOfWhatCanShip is Orders' price source (APR-I5): one read for a quote,
// tenant-isolated; a product's MRP is the LOWEST printed MRP among the batches FEFO may allocate (free
// units, an expiry the company may still sell), never an expired, sold-out or wholly held batch, and
// not the newest one; 0 when nothing can ship; an inactive product is answered inactive.
func TestProductPrices_TheLowestMRPOfWhatCanShip(t *testing.T) {
	t.Parallel()
	r := newStockRig(t)
	pool := repoFixture(t)
	reader := adapters.NewProductReader(pool, pg.NewTransactor(pool))
	w := windowAt(fixedNow, 1)

	priced := r.product(t, product.Spec{DosageForm: "Tablet", DefaultSaleRatePaise: 9500})
	r.batchAt(t, priced, monthEnd(2027, 3), 9000, 30, 0, 0)  // B1: expires first, printed ₹90
	r.batchAt(t, priced, monthEnd(2028, 6), 10000, 50, 0, 0) // B2: newer, printed ₹100
	r.batchAt(t, priced, monthEnd(2026, 1), 8000, 10, 0, 0)  // expired: never ships
	r.batchAt(t, priced, monthEnd(2027, 9), 7000, 20, 20, 0) // every unit reserved: nothing free
	r.batchAt(t, priced, monthEnd(2027, 9), 6000, 5, 0, 5)   // every unit held back
	bare := r.product(t, product.Spec{DosageForm: "Tablet", DefaultSaleRatePaise: 4000})
	r.batchAt(t, bare, monthEnd(2026, 1), 3000, 10, 0, 0) // only an expired batch
	inactive := r.product(t, product.Spec{DosageForm: "Tablet", DefaultSaleRatePaise: 2000})
	require.NoError(t, r.products.UpdateByID(r.ctx, r.tid, inactive, func(p *product.Product) (bool, error) {
		return true, p.Deactivate(r.actor, fixedNow)
	}))
	foreign := newStockRig(t)
	other := foreign.product(t, product.Spec{DosageForm: "Tablet", DefaultSaleRatePaise: 1000})

	got, err := reader.ProductPrices(r.ctx, r.tid, []string{priced.String(), bare.String(), inactive.String(), other.String()}, w.MinSellable)
	require.NoError(t, err)
	byID := map[string]int{}
	for i, p := range got {
		byID[p.ProductID] = i
	}
	require.Len(t, got, 3, "another company's product is absent")
	require.NotContains(t, byID, other.String())
	p := got[byID[priced.String()]]
	require.Equal(t, int64(9000), p.MrpPaise, "the lowest MRP among the batches that can ship: B1's ₹90, not the newer B2's ₹100")
	require.Equal(t, int64(9500), p.DefaultSaleRatePaise)
	require.True(t, p.Active)
	require.Equal(t, int32(500), p.GstRateBps)
	require.Equal(t, "3004", p.HSN, "PUR-I26: the sales line carries the product's HSN")
	require.Zero(t, got[byID[bare.String()]].MrpPaise, "no batch that can ship: no MRP")
	require.False(t, got[byID[inactive.String()]].Active)
}

// The price read is one indexed read per quote line under a custom and a generic plan, whatever the
// company's size, with realistic statistics: 6 companies x 2,000 products (five batches each) beside a
// long tail of 200 small companies (3 products, one batch each). The tail is what a SaaS table holds,
// and it is what flips a company-led read: the planner prices "tenant_id = <a parameter or an outer
// column>" at 1 / n_distinct(tenant_id) of the table, here ~60 products and ~300 batches, never a big
// company's 2,000 and 10,000, so a company-led index looks as cheap as the quote's keys and then reads
// the whole company (a generic plan walked idx_products_tenant_created_keyset with the ids as a filter;
// a custom plan ANDed each product's batches with idx_inventory_batches_tenant_expiry, the company's 6,000 sellable
// batches per line). So every products read is a unique-key probe of a quote id (pgtest.RequireProbes:
// the key is a property, products_pkey and uq_products_id_tenant tie on B-tree height), each product's
// batches come through idx_batches_product (product, then the expiry bound) and no other index, never a
// Seq Scan, never a Sort (MIN needs no order).
func TestProductPrices_IsOneIndexedReadUnderCustomAndGenericPlans(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	// companies md5('pp' || 0..5) are the big six, md5('pp' || 6..205) the tail: the clone is dropped with the test
	owner := seedOwner(t, "pp", 206, "inventory.batches", "inventory.products")
	for _, seed := range []string{
		`INSERT INTO inventory.products (id, tenant_id, sku, name, dosage_form, pack_size, hsn_code, gst_rate_bps,
			default_sale_rate_paise, created_at, updated_at, created_by_membership_id)
		SELECT md5('ppp' || g)::uuid, md5('pp' || (g % 6))::uuid, 'SKU-' || g, 'Product ' || g, 'Tablet', '10x10', '3004', 500,
		       900, now() - (g || ' minutes')::interval, now(), gen_random_uuid()
		FROM generate_series(1, 12000) g`,
		`INSERT INTO inventory.batches (id, product_id, tenant_id, batch_number, manufacture_date, expiry_date,
			manufacturer_name, manufacturing_licence_number, mrp_paise, purchase_price_paise, quantity_on_hand, quantity_reserved, created_at, updated_at, created_by_membership_id)
		SELECT md5('ppb' || g)::uuid, md5('ppp' || (g / 5))::uuid, md5('pp' || ((g / 5) % 6))::uuid, 'LOT-' || g,
		       DATE '2025-01-01', DATE '2026-01-31' + ((g % 5) * 6 || ' months')::interval, 'Maker', 'LIC-1',
		       1000 + (g % 5) * 10, 500, 100, CASE WHEN g % 7 = 0 THEN 100 ELSE 0 END, now(), now(), gen_random_uuid()
		FROM generate_series(5, 60004) g`,
	} {
		_, err := owner.Exec(ctx, seed)
		require.NoError(t, err)
	}
	pgtest.SeedTail(t, owner, pgtest.Tail{Seed: "pp", From: 6, To: 205, Each: 3, Like: pgtest.Company("pp", 0)}, "inventory.products", "inventory.batches")
	sharedPG.Analyze(t, "inventory.products", "inventory.batches")
	var tenantID uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('pp0')::uuid`).Scan(&tenantID))
	quote := make([]string, 0, 20)
	for g := 6; len(quote) < 20; g += 6 {
		var id uuid.UUID
		require.NoError(t, owner.QueryRow(ctx, `SELECT md5('ppp' || $1::int)::uuid`, g).Scan(&id))
		quote = append(quote, id.String())
	}
	requireKeyProbePlans(t, tenantID, "ListProductPrices", map[string]any{
		"tenant_id": tenantID, "ids": quote, "min_sellable": time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC),
	}, productPricesBatchIndexes)
}

// The reads driven by a list of product ids (ListProductFacts, ListProductPrices) hold their key probe
// beside the most hostile tail a SaaS table can hold: one company of 300 products beside 5,000
// one-product companies (sign-ups that never got past a first product), so the planner prices the
// company at about one product. With the company check inside the LIMIT 1 probe (`tenant_id = $n AND
// id = x.id`), a generic plan then served the probe from idx_products_tenant_created_keyset, a walk of
// the company's products with the id as an index filter (HomeProductNames flipped the same way, lane
// HS); with the probe fixing only the id and the company checked outside it (the product key probe,
// sql/home_facts.sql), no company-led index can serve it. Every products read is a unique-key probe, the
// prices' batches come through idx_batches_product alone, no Seq Scan, no Sort.
func TestProductKeyProbes_HoldTheKeyBesideOneProductCompanies(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	// md5('pk0') is the company, md5('pk' || 1..5000) the tail: the clone is dropped with the test
	owner := seedOwner(t, "pk", 5001, "inventory.batches", "inventory.products")
	for _, seed := range []string{
		`INSERT INTO inventory.products (id, tenant_id, sku, name, dosage_form, pack_size, hsn_code, gst_rate_bps,
			default_sale_rate_paise, created_at, updated_at, created_by_membership_id)
		SELECT md5('pkp' || g)::uuid, md5('pk0')::uuid, 'SKU-' || g, 'Product ' || g, 'Tablet', '10x10', '3004', 500,
		       900, now() - (g || ' minutes')::interval, now(), gen_random_uuid()
		FROM generate_series(1, 300) g`,
		`INSERT INTO inventory.batches (id, product_id, tenant_id, batch_number, manufacture_date, expiry_date,
			manufacturer_name, manufacturing_licence_number, mrp_paise, purchase_price_paise, quantity_on_hand, created_at, updated_at, created_by_membership_id)
		SELECT md5('pkb' || g || '-' || k)::uuid, md5('pkp' || g)::uuid, md5('pk0')::uuid, 'LOT-' || g || '-' || k,
		       DATE '2025-01-01', DATE '2026-01-31' + (k * 6 || ' months')::interval, 'Maker', 'LIC-1',
		       1000 + k * 10, 500, 100, now(), now(), gen_random_uuid()
		FROM generate_series(1, 300) g CROSS JOIN generate_series(0, 4) k`,
	} {
		_, err := owner.Exec(ctx, seed)
		require.NoError(t, err)
	}
	pgtest.SeedTail(t, owner, pgtest.Tail{Seed: "pk", From: 1, To: 5000, Each: 1, Like: pgtest.Company("pk", 0)}, "inventory.products", "inventory.batches")
	sharedPG.Analyze(t, "inventory.products", "inventory.batches")
	var tenantID uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('pk0')::uuid`).Scan(&tenantID))
	rows, err := owner.Query(ctx, `SELECT md5('pkp' || g)::uuid::text FROM generate_series(15, 300, 15) g`)
	require.NoError(t, err)
	asked, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)

	for name, others := range map[string][]string{
		"ListProductFacts":  {},
		"ListProductPrices": productPricesBatchIndexes,
	} {
		t.Run(name, func(t *testing.T) { // arch-test:serial — the statements share one seeded company
			requireKeyProbePlans(t, tenantID, name, map[string]any{
				"tenant_id": tenantID, "ids": asked, "min_sellable": time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC),
			}, others)
		})
	}
}

// requireKeyProbePlans plans the products.sql statement name under a custom and a generic plan in the
// company's session and requires every products read to be a unique-key probe of an asked id, the other
// indexes to be exactly others, no Seq Scan and no Sort.
func requireKeyProbePlans(t *testing.T, tenantID uuid.UUID, name string, named map[string]any, others []string) {
	t.Helper()
	ctx := t.Context()
	productKeys := pgtest.UniqueKeysWith(t, sharedPG.Pool(t), "inventory.products", "id")
	st := pgtest.ShippedStatement(t, "sql/products.sql", name)
	args := st.Args(t, nil, named)
	for mode, plan := range map[string]func(pgx.Tx) (string, error){
		"custom":  func(tx pgx.Tx) (string, error) { return st.Plan(ctx, tx, args...) },
		"generic": func(tx pgx.Tx) (string, error) { return st.GenericPlan(ctx, tx, args...) },
	} {
		tx, err := sharedPG.Pool(t).Begin(ctx)
		require.NoError(t, err)
		rlstest.SetSessionTenant(t, ctx, tx, tenantID.String())
		got, err := plan(tx)
		require.NoError(t, tx.Rollback(ctx))
		require.NoError(t, err)
		productKeys.RequireProbes(t, got, name+" "+mode+" plan")
		read := slices.DeleteFunc(pgtest.IndexNames(got), func(index string) bool {
			_, key := productKeys.Indexes[index]
			return key
		})
		require.Equal(t, others, read, "%s %s plan reads other indexes:\n%s", name, mode, got)
		require.NotContains(t, got, `"Node Type": "Seq Scan"`, "%s %s plan scans a whole table:\n%s", name, mode, got)
		require.NotContains(t, got, `"Node Type": "Sort"`, "%s %s plan sorts:\n%s", name, mode, got)
	}
}

// productPricesBatchIndexes: every index the price read uses beside the products key it probes: each
// product's batches by idx_batches_product (exact; a change is a plan change to judge).
var productPricesBatchIndexes = []string{"idx_batches_product"}
