//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — the plan gate seeds thousands of rows in a few statements as the schema
// owner and plans the SHIPPED statement text (read out of the sqlc file); the repositories insert one
// aggregate at a time.

package adapters_test

import (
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

// The price read is one indexed read for the whole quote under a custom and a generic plan, with
// realistic statistics (6 companies x 2,000 products, five batches each): the quote's products by the
// company's key, each one's batches through idx_batches_product (product, then the expiry bound), never
// a Seq Scan, never a Sort (MIN needs no order).
func TestProductPrices_IsOneIndexedReadUnderCustomAndGenericPlans(t *testing.T) {
	ctx := t.Context()
	owner := seedOwner(t, "pp", "inventory.batches", "inventory.products")
	_, err := owner.Exec(ctx, `INSERT INTO inventory.products (id, tenant_id, sku, name, dosage_form, pack_size, hsn_code, gst_rate_bps,
			default_sale_rate_paise, created_at, updated_at, created_by_membership_id)
		SELECT md5('ppp' || g)::uuid, md5('pp' || (g % 6))::uuid, 'SKU-' || g, 'Product ' || g, 'Tablet', '10x10', '3004', 500,
		       900, now() - (g || ' minutes')::interval, now(), gen_random_uuid()
		FROM generate_series(1, 12000) g`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO inventory.batches (id, product_id, tenant_id, batch_number, manufacture_date, expiry_date,
			manufacturer_name, manufacturing_licence_number, mrp_paise, purchase_price_paise, quantity_on_hand, quantity_reserved, created_at, updated_at, created_by_membership_id)
		SELECT md5('ppb' || g)::uuid, md5('ppp' || (g / 5))::uuid, md5('pp' || ((g / 5) % 6))::uuid, 'LOT-' || g,
		       DATE '2025-01-01', DATE '2026-01-31' + ((g % 5) * 6 || ' months')::interval, 'Maker', 'LIC-1',
		       1000 + (g % 5) * 10, 500, 100, CASE WHEN g % 7 = 0 THEN 100 ELSE 0 END, now(), now(), gen_random_uuid()
		FROM generate_series(5, 60004) g`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE inventory.products; ANALYZE inventory.batches`)
	require.NoError(t, err)
	var tenantID uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('pp0')::uuid`).Scan(&tenantID))
	quote := make([]string, 0, 20)
	for g := 6; len(quote) < 20; g += 6 {
		var id uuid.UUID
		require.NoError(t, owner.QueryRow(ctx, `SELECT md5('ppp' || $1::int)::uuid`, g).Scan(&id))
		quote = append(quote, id.String())
	}

	st := pgtest.ShippedStatement(t, "sql/products.sql", "ListProductPrices")
	args := st.Args(t, nil, map[string]any{
		"tenant_id": tenantID, "ids": quote, "min_sellable": time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC),
	})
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
		require.Equal(t, productPricesIndexes, pgtest.IndexNames(got), "%s plan reads other indexes:\n%s", mode, got)
		require.NotContains(t, got, `"Node Type": "Seq Scan"`, "%s plan scans a whole table:\n%s", mode, got)
		require.NotContains(t, got, `"Node Type": "Sort"`, "%s plan sorts:\n%s", mode, got)
	}
}

// productPricesIndexes: the quote's products by their (id, tenant_id) key, and each product's batches
// by idx_batches_product (exact; a change is a plan change to judge).
var productPricesIndexes = []string{"idx_batches_product", "uq_products_id_tenant"}
