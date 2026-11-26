//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; seeding is a bounded loop of short statements.
// arch-test:sql-contract — the Home reads of inventory (home_facts.sql), run on real Postgres under RLS.
// arch-test:parallel-safe — every test mints a FRESH tenant and the tables are RLS-scoped.

package adapters_test

import (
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
func TestHomeFacts_Statements_NeverSeqScan(t *testing.T) {
	pool := repoFixture(t)
	tid := seedTenant(t, pool)
	var seeds []stockSeed
	for i := range 150 {
		seeds = append(seeds, stockSeed{expiry: expiry.MonthEnd(2025+i/12, time.Month(1+i%12)), onHand: int64(i % 3), quarantined: int64(i % 2 * (i % 3))})
	}
	seedProductWithBatches(t, tid, "BULK", 5, 90, seeds...)
	conn, err := pool.Acquire(t.Context())
	require.NoError(t, err)
	defer conn.Release()
	rlstest.SetSessionTenantPersistent(t, t.Context(), conn.Conn(), tid.String())
	for _, table := range []string{"inventory.batches", "inventory.products"} {
		_, err = conn.Exec(t.Context(), "ANALYZE "+table)
		require.NoError(t, err)
	}
	_, err = conn.Exec(t.Context(), "SET enable_seqscan = off")
	require.NoError(t, err)

	named := map[string]any{
		"tenant_id": tid.String(), "today": time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC),
		"horizon": time.Date(2027, 11, 24, 0, 0, 0, 0, time.UTC), "min_sellable": time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC),
		"per_kind": int32(3), "ids": []string{ids.NewV7().String()},
	}
	for name, index := range map[string]string{
		"HomeStockExpiry":  `"Index Name": "idx_batches_tenant_expiry_stocked"`,
		"HomeStockHeld":    `"Index Name": "idx_batches_tenant_held"`,
		"HomeStockLow":     `"Index Name": "`,
		"HomeProductNames": `"Index Name": "`,
	} {
		st := pgtest.ShippedStatement(t, "sql/home_facts.sql", name)
		for mode, plan := range map[string]func(pgx.Tx) (string, error){
			"custom":  func(tx pgx.Tx) (string, error) { return st.Plan(t.Context(), tx, st.Args(nil, named)...) },
			"generic": func(tx pgx.Tx) (string, error) { return st.GenericPlan(t.Context(), tx, st.Args(nil, named)...) },
		} {
			tx, berr := conn.Begin(t.Context())
			require.NoError(t, berr)
			got, perr := plan(tx)
			require.NoError(t, tx.Rollback(t.Context()))
			require.NoError(t, perr)
			require.Contains(t, got, index, "%s (%s):\n%s", name, mode, got)
			require.False(t, strings.Contains(got, `"Node Type": "Seq Scan"`), "%s (%s) seq-scans:\n%s", name, mode, got)
		}
	}
}
