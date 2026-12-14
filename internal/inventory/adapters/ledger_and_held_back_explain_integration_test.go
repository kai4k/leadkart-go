//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — seeds tens of thousands of rows in a few statements as the schema owner and
// reads the plans of the SHIPPED statement text (read out of the sqlc file); the repositories insert one
// aggregate at a time.

package adapters_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// The indexes the C-7 plans read, exactly (measured on the seeds below; a change is a plan change to judge):
// both start from the partial index over the batches holding units back.
var (
	quarantinedCustom  = []string{"idx_batches_tenant_quarantined", "idx_products_tenant_active", "uq_batches_product_number"}
	quarantinedGeneric = []string{"idx_batches_tenant_quarantined", "idx_products_tenant_created_keyset", "uq_batches_product_number"}
)

// exactly requires the plan to read the indexes named (sorted), no other.
func exactly(want []string) func(*testing.T, string, []string) {
	return func(t *testing.T, mode string, got []string) {
		t.Helper()
		require.Equal(t, want, got, "%s plan reads other indexes than its own", mode)
	}
}

// requirePlans plans st under a custom and a generic plan, hands each plan's indexes to check, and
// refuses a sequential scan.
func requirePlans(t *testing.T, tenantID uuid.UUID, st pgtest.Statement, args []any, custom, generic func(*testing.T, string, []string)) {
	t.Helper()
	ctx := t.Context()
	for _, p := range []struct {
		mode  string
		check func(*testing.T, string, []string)
		plan  func(pgx.Tx) (string, error)
	}{
		{"custom", custom, func(tx pgx.Tx) (string, error) { return st.Plan(ctx, tx, args...) }},
		{"generic", generic, func(tx pgx.Tx) (string, error) { return st.GenericPlan(ctx, tx, args...) }},
	} {
		tx, err := sharedPG.Pool().Begin(ctx)
		require.NoError(t, err)
		rlstest.SetSessionTenant(t, ctx, tx, tenantID.String())
		got, err := p.plan(tx)
		require.NoError(t, tx.Rollback(ctx))
		require.NoError(t, err)
		p.check(t, p.mode, pgtest.IndexNames(got))
		require.False(t, strings.Contains(got, `"Node Type": "Seq Scan"`), "%s plan scans a whole table:\n%s", p.mode, got)
	}
}

// ledgerIndexes: the product's own keyset index, and each line's batch read by its key or by the
// product (the join names both, and the planner prices the batch's equivalent keys alike, so any of
// them is the statement's own), never a walk of the company's batches (idx_batches_tenant_expiry).
func ledgerIndexes(t *testing.T, mode string, got []string) {
	t.Helper()
	require.Len(t, got, 2, "%s plan: %v", mode, got)
	require.Contains(t, got, "idx_movements_product_keyset", "%s plan does not walk the product's ledger index: %v", mode, got)
	batch := got[0]
	if batch == "idx_movements_product_keyset" {
		batch = got[1]
	}
	require.Contains(t, []string{"batches_pkey", "uq_batches_id_tenant", "uq_batches_product_number", "idx_batches_product"}, batch,
		"%s plan joins the batch by %s, not by its key or its product", mode, batch)
}

// seedOwner opens the owner connection a plan gate seeds through, and gives what it seeded (matched by
// tenant) back when the test ends, with its pages and statistics: the rows land in the package's shared
// tables, whose statistics every later gate reads (RG2-M9). The gate's companies are md5(tenantSeed || g)
// for g in [0, companies), so one give-back (one DELETE and one VACUUM FULL per table) covers them all.
func seedOwner(t *testing.T, tenantSeed string, companies int, tables ...string) *pgx.Conn {
	t.Helper()
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	seeded := make([]pgtest.Rows, 0, len(tables))
	for _, table := range tables {
		seeded = append(seeded, pgtest.Rows{Table: table, Where: `tenant_id IN (SELECT md5($1::text || g)::uuid FROM generate_series(0, $2::int - 1) g)`, Args: []any{tenantSeed, companies}})
	}
	sharedPG.GiveBack(t, seeded...)
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	return owner
}

// seedTail seeds, through a seedOwner connection, the long tail of small companies a plan gate plans
// beside: companies md5(tenantSeed || k) for k in [from, to], each with productsEach products
// md5(tenantSeed || 'tp' || k || '-' || g) and one sellable batch each md5(tenantSeed || 'tb' || k ||
// '-' || g), g in [1, productsEach]. A SaaS table holds such a tail, and it is what flips a company-led
// read: the planner prices "tenant_id = <a parameter or an outer column>" at 1 / n_distinct(tenant_id)
// of the table, far below a real company's rows. seedOwner's give-back takes the tail back when to is
// below its company count.
func seedTail(t *testing.T, owner *pgx.Conn, tenantSeed string, from, to, productsEach int) {
	t.Helper()
	for _, stmt := range []string{
		`INSERT INTO inventory.products (id, tenant_id, sku, name, dosage_form, pack_size, hsn_code, gst_rate_bps,
			default_sale_rate_paise, created_at, updated_at, created_by_membership_id)
		SELECT md5($1::text || 'tp' || k || '-' || g)::uuid, md5($1::text || k)::uuid, 'SKU-' || g, 'Product ' || g, 'Tablet', '10x10', '3004', 500,
		       900, now() - (g || ' minutes')::interval, now(), gen_random_uuid()
		FROM generate_series($2::int, $3::int) k CROSS JOIN generate_series(1, $4::int) g`,
		`INSERT INTO inventory.batches (id, product_id, tenant_id, batch_number, manufacture_date, expiry_date,
			manufacturer_name, manufacturing_licence_number, mrp_paise, purchase_price_paise, quantity_on_hand, created_at, updated_at, created_by_membership_id)
		SELECT md5($1::text || 'tb' || k || '-' || g)::uuid, md5($1::text || 'tp' || k || '-' || g)::uuid, md5($1::text || k)::uuid, 'LOT-' || g,
		       DATE '2025-01-01', DATE '2027-06-30', 'Maker', 'LIC-1', 1000, 500, 100, now(), now(), gen_random_uuid()
		FROM generate_series($2::int, $3::int) k CROSS JOIN generate_series(1, $4::int) g`,
	} {
		_, err := owner.Exec(t.Context(), stmt, tenantSeed, from, to, productsEach)
		require.NoError(t, err, stmt)
	}
}

// C-5: a product's ledger is a short walk of its own index, not a scan of the company's movements, under
// a custom and a generic plan, beside a long tail of small companies (a tail of 5,000 one-product
// companies was also measured green, 2026-12-14).
func TestProductLedgerRead_UsesItsKeysetIndexUnderCustomAndGenericPlans(t *testing.T) {
	ctx := t.Context()
	owner := seedOwner(t, "lt", 206, "inventory.stock_movements", "inventory.batches", "inventory.products")
	// 6 companies x 10 products x 1,000 movements, 3 batches per product
	_, err := owner.Exec(ctx, `INSERT INTO inventory.batches (id, product_id, tenant_id, batch_number, manufacture_date, expiry_date,
			manufacturer_name, manufacturing_licence_number, mrp_paise, purchase_price_paise, quantity_on_hand, created_at, updated_at, created_by_membership_id)
		SELECT md5('lb' || g)::uuid, md5('lp' || (g / 3))::uuid, md5('lt' || ((g / 3) % 6))::uuid, 'LOT-' || g,
		       DATE '2026-01-01', DATE '2028-01-31', 'Maker', 'LIC-1', 1000, 500, 100, now(), now(), gen_random_uuid()
		FROM generate_series(0, 179) g`)
	require.NoError(t, err)
	// and 1,000 more batches per company with no movement: a company's batch table is not tiny
	_, err = owner.Exec(ctx, `INSERT INTO inventory.batches (id, product_id, tenant_id, batch_number, manufacture_date, expiry_date,
			manufacturer_name, manufacturing_licence_number, mrp_paise, purchase_price_paise, quantity_on_hand, created_at, updated_at, created_by_membership_id)
		SELECT md5('lb' || g)::uuid, md5('lp' || (g / 3))::uuid, md5('lt' || ((g / 3) % 6))::uuid, 'LOT-' || g,
		       DATE '2026-01-01', DATE '2028-01-31', 'Maker', 'LIC-1', 1000, 500, 100, now(), now(), gen_random_uuid()
		FROM generate_series(180, 6179) g`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO inventory.stock_movements (id, batch_id, product_id, tenant_id, type, quantity, quantity_on_hand_after,
			reason, actor_membership_id, occurred_at)
		SELECT gen_random_uuid(), md5('lb' || (g % 180))::uuid, md5('lp' || ((g % 180) / 3))::uuid, md5('lt' || (((g % 180) / 3) % 6))::uuid,
		       'inbound', 1, 100, 'seed', gen_random_uuid(), now() - (g || ' minutes')::interval
		FROM generate_series(1, 60000) g`)
	require.NoError(t, err)
	// beside a long tail of 200 small companies (md5('lt' || 6..205)): 3 products with one batch and 10
	// movements each, so "tenant_id = $n" is priced at 1 / n_distinct of a SaaS table, not of six big ones
	seedTail(t, owner, "lt", 6, 205, 3)
	_, err = owner.Exec(ctx, `INSERT INTO inventory.stock_movements (id, batch_id, product_id, tenant_id, type, quantity, quantity_on_hand_after,
			reason, actor_membership_id, occurred_at)
		SELECT gen_random_uuid(), md5('lttb' || k || '-' || g)::uuid, md5('lttp' || k || '-' || g)::uuid, md5('lt' || k)::uuid,
		       'inbound', 1, 100, 'seed', gen_random_uuid(), now() - (m || ' minutes')::interval
		FROM generate_series(6, 205) k CROSS JOIN generate_series(1, 3) g CROSS JOIN generate_series(1, 10) m`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE inventory.batches; ANALYZE inventory.stock_movements`)
	require.NoError(t, err)
	var tenantID, productID uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('lt0')::uuid, md5('lp0')::uuid`).Scan(&tenantID, &productID))

	st := pgtest.ShippedStatement(t, "sql/stock_movements.sql", "ListMovementsByProductPage")
	for name, typ := range map[string]string{"every type": "", "one type": "inbound"} {
		t.Run(name, func(t *testing.T) { // arch-test:serial — shares the seeded tenant and one pooled connection
			args := st.Args(t, nil, map[string]any{
				"tenant_id": tenantID, "product_id": productID, "type": typ,
				"cursor_occurred_at": pagination.FirstPageSortValue().Add(0 * time.Second), "cursor_id": uuid.Max, "row_limit": 51,
			})
			requirePlans(t, tenantID, st, args, ledgerIndexes, ledgerIndexes)
		})
	}
}

// C-7: "which products hold stock back" starts from the partial index over the few batches with
// quarantined units under a custom AND a generic plan (RG2-M10: the gate planned only the custom one),
// never a scan of the company's batches from the start. Beside a long tail of small companies, as the
// Home and price gates (a tail of 5,000 one-product companies was also measured green, 2026-12-14).
func TestQuarantinedProductsRead_UsesThePartialIndexUnderCustomAndGenericPlans(t *testing.T) {
	ctx := t.Context()
	owner := seedOwner(t, "qt", 206, "inventory.batches", "inventory.products")
	// 6 companies x 2,000 products with one batch each; one product in 100 holds quarantined units
	_, err := owner.Exec(ctx, `INSERT INTO inventory.products (id, tenant_id, sku, name, dosage_form, pack_size, hsn_code, gst_rate_bps, created_at, updated_at, created_by_membership_id)
		SELECT md5('qp' || g)::uuid, md5('qt' || (g % 6))::uuid, 'SKU-' || g, 'Product ' || g, 'Tablet', '10x10', '3004', 500,
		       now() - (g || ' minutes')::interval, now(), gen_random_uuid()
		FROM generate_series(1, 12000) g`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO inventory.batches (id, product_id, tenant_id, batch_number, manufacture_date, expiry_date,
			manufacturer_name, manufacturing_licence_number, mrp_paise, purchase_price_paise, quantity_on_hand, quantity_quarantined, created_at, updated_at, created_by_membership_id)
		SELECT md5('qb' || g)::uuid, md5('qp' || g)::uuid, md5('qt' || (g % 6))::uuid, 'LOT-' || g,
		       DATE '2026-01-01', DATE '2028-01-31', 'Maker', 'LIC-1', 1000, 500, 100, CASE WHEN g % 100 = 0 THEN 10 ELSE 0 END, now(), now(), gen_random_uuid()
		FROM generate_series(1, 12000) g`)
	require.NoError(t, err)
	// beside a long tail of 200 small companies (md5('qt' || 6..205)): 3 products with one batch each
	seedTail(t, owner, "qt", 6, 205, 3)
	_, err = owner.Exec(ctx, `ANALYZE inventory.products; ANALYZE inventory.batches`)
	require.NoError(t, err)
	var tenantID uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('qt0')::uuid`).Scan(&tenantID))

	st := pgtest.ShippedStatement(t, "sql/products.sql", "ListProductStockPage")
	args := st.Args(t, nil, map[string]any{
		"tenant_id": tenantID, "min_sellable": time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), "include_active": true, "include_inactive": false,
		"search": "", "category": "", "dosage_form": "", "manufacturer": "", "low_stock": false, "quarantined": true, "missing": "",
		"expiring_filter": false, "expiring_upper": time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC),
		"cursor_created_at": pagination.FirstPageSortValue(), "cursor_id": uuid.Max, "limit": 51,
	})
	requirePlans(t, tenantID, st, args, exactly(quarantinedCustom), exactly(quarantinedGeneric))
}
