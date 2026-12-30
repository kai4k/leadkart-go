//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.
// arch-test:no-synctest — a real Postgres can't be virtualised by synctest.
// owner and plans the SHIPPED statement text (read out of the sqlc file); the repositories insert one
// aggregate at a time.

package adapters_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	ownerseed "github.com/leadkart/leadkart-go/internal/common/pgtest/ownerseed/db"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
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

// Orders asks for prices from inside its own transaction (a confirm holds row locks): the read runs on that
// connection, so a pool with none to spare still answers.
func TestProductPrices_JoinsTheCallersTransaction(t *testing.T) {
	t.Parallel()
	r := newStockRig(t)
	id := r.product(t, product.Spec{DosageForm: "Tablet", DefaultSaleRatePaise: 1000})
	cfg := repoFixture(t).Config()
	cfg.MaxConns, cfg.MinConns = 1, 0
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	tx := pg.NewTransactor(pool)
	reader := adapters.NewProductReader(pool, tx)
	ctx, cancel := context.WithTimeout(tenancy.WithID(t.Context(), r.tid), 10*time.Second)
	defer cancel()

	require.NoError(t, tx.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		got, err := reader.ProductPrices(ctx, r.tid, []string{id.String()}, fixedNow)
		require.Len(t, got, 1)
		return err
	}))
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
	seed := ownerseed.New(owner)
	require.NoError(t, seed.SeedPricedProducts(ctx))
	require.NoError(t, seed.SeedPricedBatches(ctx))
	pgtest.SeedTail(t, owner, pgtest.Tail{Seed: "pp", From: 6, To: 205, Each: 3, Like: pgtest.Company("pp", 0)}, "inventory.products", "inventory.batches")
	sharedPG.Analyze(t, "inventory.products", "inventory.batches")
	tenantText, err := seed.Md5Uuid(ctx, "pp0")
	require.NoError(t, err)
	tenantID := uuid.MustParse(tenantText)
	quote, err := seed.PricedProductIDs(ctx)
	require.NoError(t, err)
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
// sql/inventory_home_figures.sql), no company-led index can serve it. Every products read is a unique-key probe, the
// prices' batches come through idx_batches_product alone, no Seq Scan, no Sort.
func TestProductKeyProbes_HoldTheKeyBesideOneProductCompanies(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	// md5('pk0') is the company, md5('pk' || 1..5000) the tail: the clone is dropped with the test
	owner := seedOwner(t, "pk", 5001, "inventory.batches", "inventory.products")
	seed := ownerseed.New(owner)
	require.NoError(t, seed.SeedKeyProbeProducts(ctx))
	require.NoError(t, seed.SeedKeyProbeBatches(ctx))
	pgtest.SeedTail(t, owner, pgtest.Tail{Seed: "pk", From: 1, To: 5000, Each: 1, Like: pgtest.Company("pk", 0)}, "inventory.products", "inventory.batches")
	sharedPG.Analyze(t, "inventory.products", "inventory.batches")
	tenantText, err := seed.Md5Uuid(ctx, "pk0")
	require.NoError(t, err)
	tenantID := uuid.MustParse(tenantText)
	asked, err := seed.KeyProbeProductIDs(ctx)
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
		rlstest.SetSessionTenant(t, ctx, tx, tenancy.ID(tenantID.String()))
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
