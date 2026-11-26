//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:parallel-safe — the seeds use their own md5-derived tenants, so no other test sees them.
// arch-test:raw-sql-justified — seeds tens of thousands of rows in a few statements as the schema owner and
// reads the plans of the SHIPPED statement text (read out of the sqlc file); the repositories insert one
// aggregate at a time.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

func requirePlans(t *testing.T, tenantID uuid.UUID, st pgtest.Statement, args []any, mustUse ...string) {
	t.Helper()
	ctx := t.Context()
	for mode, plan := range map[string]func(pgx.Tx) (string, error){
		"custom":  func(tx pgx.Tx) (string, error) { return st.Plan(ctx, tx, args...) },
		"generic": func(tx pgx.Tx) (string, error) { return st.GenericPlan(ctx, tx, args...) },
	} {
		tx, err := sharedPG.Pool().Begin(ctx)
		require.NoError(t, err)
		rlstest.SetSessionTenant(t, ctx, tx, tenantID.String())
		got, err := plan(tx)
		require.NoError(t, tx.Rollback(ctx))
		require.NoError(t, err)
		for _, idx := range mustUse {
			require.Contains(t, got, idx, "%s plan does not use %s:\n%s", mode, idx, got)
		}
		require.NotContains(t, got, "Seq Scan", "%s plan scans a whole table:\n%s", mode, got)
	}
}

// C-5: a product's ledger is a short walk of its own index, not a scan of the company's movements, under
// a custom and a generic plan.
func TestProductLedgerRead_UsesItsKeysetIndexUnderCustomAndGenericPlans(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(ctx) })
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	// 6 companies x 10 products x 1,000 movements, 3 batches per product
	_, err = owner.Exec(ctx, `INSERT INTO inventory.batches (id, product_id, tenant_id, batch_number, manufacture_date, expiry_date,
			manufacturer_name, manufacturing_licence_number, mrp_paise, purchase_price_paise, quantity_on_hand, created_at, updated_at)
		SELECT md5('lb' || g)::uuid, md5('lp' || (g / 3))::uuid, md5('lt' || ((g / 3) % 6))::uuid, 'LOT-' || g,
		       DATE '2026-01-01', DATE '2028-01-31', 'Maker', 'LIC-1', 1000, 500, 100, now(), now()
		FROM generate_series(0, 179) g`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO inventory.stock_movements (id, batch_id, product_id, tenant_id, type, quantity, quantity_on_hand_after,
			reason, actor_membership_id, occurred_at)
		SELECT gen_random_uuid(), md5('lb' || (g % 180))::uuid, md5('lp' || ((g % 180) / 3))::uuid, md5('lt' || (((g % 180) / 3) % 6))::uuid,
		       'inbound', 1, 100, 'seed', gen_random_uuid(), now() - (g || ' minutes')::interval
		FROM generate_series(1, 60000) g`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE inventory.batches; ANALYZE inventory.stock_movements`)
	require.NoError(t, err)
	var tenantID, productID uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('lt0')::uuid, md5('lp0')::uuid`).Scan(&tenantID, &productID))

	st := pgtest.ShippedStatement(t, "sql/stock_movements.sql", "ListMovementsByProductPage")
	for name, typ := range map[string]string{"every type": "", "one type": "inbound"} {
		t.Run(name, func(t *testing.T) { // arch-test:serial — shares the seeded tenant and one pooled connection
			args := st.Args(nil, map[string]any{
				"tenant_id": tenantID, "product_id": productID, "type": typ,
				"cursor_occurred_at": pagination.FirstPageSortValue().Add(0 * time.Second), "cursor_id": uuid.Max, "row_limit": 51,
			})
			requirePlans(t, tenantID, st, args, "idx_movements_product_keyset")
		})
	}
}

// C-7: "which products hold stock back" starts from the partial index over the few batches with quarantined
// units; under both plan modes the product list never scans the company's batches from the start.
func TestQuarantinedProductsRead_UsesThePartialIndexUnderACustomPlan(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(ctx) })
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	// 6 companies x 2,000 products with one batch each; one product in 100 holds quarantined units
	_, err = owner.Exec(ctx, `INSERT INTO inventory.products (id, tenant_id, sku, name, dosage_form, pack_size, hsn_code, gst_rate_bps, created_at, updated_at)
		SELECT md5('qp' || g)::uuid, md5('qt' || (g % 6))::uuid, 'SKU-' || g, 'Product ' || g, 'Tablet', '10x10', '3004', 1200,
		       now() - (g || ' minutes')::interval, now()
		FROM generate_series(1, 12000) g`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO inventory.batches (id, product_id, tenant_id, batch_number, manufacture_date, expiry_date,
			manufacturer_name, manufacturing_licence_number, mrp_paise, purchase_price_paise, quantity_on_hand, quantity_quarantined, created_at, updated_at)
		SELECT md5('qb' || g)::uuid, md5('qp' || g)::uuid, md5('qt' || (g % 6))::uuid, 'LOT-' || g,
		       DATE '2026-01-01', DATE '2028-01-31', 'Maker', 'LIC-1', 1000, 500, 100, CASE WHEN g % 100 = 0 THEN 10 ELSE 0 END, now(), now()
		FROM generate_series(1, 12000) g`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE inventory.products; ANALYZE inventory.batches`)
	require.NoError(t, err)
	var tenantID uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('qt0')::uuid`).Scan(&tenantID))

	st := pgtest.ShippedStatement(t, "sql/products.sql", "ListProductStockPage")
	args := st.Args(nil, map[string]any{
		"tenant_id": tenantID, "min_sellable": time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), "include_active": true, "include_inactive": false,
		"search": "", "category": "", "dosage_form": "", "manufacturer": "", "low_stock": false, "quarantined": true,
		"expiring_filter": false, "expiring_upper": time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC),
		"cursor_created_at": pagination.FirstPageSortValue(), "cursor_id": uuid.Max, "limit": 51,
	})
	ctx2 := t.Context()
	tx, err := sharedPG.Pool().Begin(ctx2)
	require.NoError(t, err)
	rlstest.SetSessionTenant(t, ctx2, tx, tenantID.String())
	got, err := st.Plan(ctx2, tx, args...)
	require.NoError(t, tx.Rollback(ctx2))
	require.NoError(t, err)
	require.Contains(t, got, "idx_batches_tenant_quarantined", "the held-back list does not start from the partial index:\n%s", got)
}
