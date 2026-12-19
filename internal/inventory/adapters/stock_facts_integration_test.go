//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; each test writes a handful of rows.
// arch-test:sql-contract — the stock facts projection (stock_facts.sql), run on real Postgres under RLS.
// arch-test:parallel-safe — every test mints a FRESH tenant and the tables are RLS-scoped.
// arch-test:raw-sql-justified — no production read returns a whole facts row, so the assertion reads it directly.

package adapters_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	inventoryevents "github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
	"github.com/leadkart/leadkart-go/internal/inventory/ports/subscribers"
)

// factsRow is a product's stored facts.
type factsRow struct {
	onHand, value, quarantined int64
	nearestExpiry              *time.Time
}

func newStockFacts(t *testing.T) *adapters.StockFacts {
	t.Helper()
	pool := repoFixture(t)
	return adapters.NewStockFacts(pool, pg.NewTransactor(pool))
}

func (r *stockRig) facts(t *testing.T, id product.ID) (factsRow, bool) {
	t.Helper()
	utx, err := repoFixture(t).Begin(t.Context())
	require.NoError(t, err)
	defer func() { _ = utx.Rollback(t.Context()) }()
	rlstest.SetSessionTenant(t, t.Context(), utx, r.tid.String())
	var f factsRow
	err = utx.QueryRow(t.Context(), `SELECT on_hand, stock_value_paise, quarantined_qty, nearest_expiry FROM inventory.product_stock_facts WHERE product_id = $1`, id.String()).
		Scan(&f.onHand, &f.value, &f.quarantined, &f.nearestExpiry)
	if errors.Is(err, pgx.ErrNoRows) {
		return factsRow{}, false
	}
	require.NoError(t, err)
	return f, true
}

func (r *stockRig) recompute(t *testing.T, ids ...product.ID) {
	t.Helper()
	require.NoError(t, newStockFacts(t).Recompute(r.ctx, r.tid, ids, nil))
}

// Recompute adds up the live batches, and running it again writes the same row.
func TestStockFacts_RecomputeIsIdempotent(t *testing.T) {
	t.Parallel()
	rig := newStockRig(t)
	p := rig.product(t, product.Spec{DosageForm: "Tablet"})
	rig.batch(t, p, monthEnd(2027, time.March), 10, 0, 10) // all set apart: not the nearest expiry, no value
	rig.batch(t, p, monthEnd(2027, time.June), 40, 15, 5)  // 35 units not set apart at 180.00
	rig.batch(t, p, monthEnd(2028, time.June), 3, 0, 0)

	want := factsRow{onHand: 53, value: 38 * 18000, quarantined: 15}
	for range 2 {
		rig.recompute(t, p, p)
		got, ok := rig.facts(t, p)
		require.True(t, ok)
		require.NotNil(t, got.nearestExpiry)
		require.Equal(t, monthEnd(2027, time.June), got.nearestExpiry.UTC())
		got.nearestExpiry = nil
		require.Equal(t, want, got)
	}
}

// A product with no batch gets a row of zeroes from its registration or import; another company's ids
// write nothing.
func TestStockFacts_ImportedProductsGetARow(t *testing.T) {
	t.Parallel()
	rig, other := newStockRig(t), newStockRig(t)
	p := rig.product(t, product.Spec{DosageForm: "Tablet"})
	theirs := other.product(t, product.Spec{DosageForm: "Tablet"})
	sub := subscribers.NewStockFactsSubscriber(command.NewRecomputeStockFactsHandler(newStockFacts(t)))

	require.NoError(t, sub.HandleProductsImported(rig.ctx, &inventoryevents.ProductsImportedV1{
		TenantIDClaim: uuid.MustParse(rig.tid.String()),
		ProductIDs:    []uuid.UUID{uuid.MustParse(p.String()), uuid.MustParse(theirs.String())},
	}))

	got, ok := rig.facts(t, p)
	require.True(t, ok)
	require.Equal(t, factsRow{}, got)
	_, ok = other.facts(t, theirs)
	require.False(t, ok)
}

// An imported batch event names batches only: their products are recomputed.
func TestStockFacts_FollowsBatchEvents(t *testing.T) {
	t.Parallel()
	rig := newStockRig(t)
	p := rig.product(t, product.Spec{DosageForm: "Tablet"})
	id := rig.batch(t, p, monthEnd(2027, time.June), 7, 0, 0)
	require.NoError(t, newStockFacts(t).Recompute(rig.ctx, rig.tid, nil, []batch.ID{id}))

	got, ok := rig.facts(t, p)
	require.True(t, ok)
	require.EqualValues(t, 7, got.onHand)
}

func TestStockFacts_QuarantineChangesTheFacts(t *testing.T) {
	t.Parallel()
	rig := newStockRig(t)
	p := rig.product(t, product.Spec{DosageForm: "Tablet"})
	id := rig.batch(t, p, monthEnd(2027, time.June), 8, 0, 0)
	rig.recompute(t, p)

	require.NoError(t, rig.batches.UpdateByID(rig.ctx, rig.tid, id, func(b *batch.Batch) (bool, error) {
		return true, b.ApplyMovement(batch.MovementQuarantine, 8, fixedNow, fixedNow)
	}))
	rig.recompute(t, p)

	got, ok := rig.facts(t, p)
	require.True(t, ok)
	require.Equal(t, factsRow{onHand: 8, quarantined: 8}, got)
}
