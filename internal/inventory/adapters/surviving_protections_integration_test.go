//go:build integration

// arch-test:no-timeout-needed — per-test clone database; each case is a few short tenant-scoped statements.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	ownerseed "github.com/leadkart/leadkart-go/internal/common/pgtest/ownerseed/db"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// Review G2 mutant: the sellable bound in the reorder scan. Units of an expired batch
// do not count as stock: a product holding only expired units is below its level.
func TestAlertScan_ReorderCountsOnlySellableStock(t *testing.T) {
	t.Parallel()
	rig := newStockRig(t)
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	w := windowAt(now, 0)

	onlyExpired := rig.product(t, product.Spec{DosageForm: "Tablet", ReorderLevel: 10})
	rig.batch(t, onlyExpired, monthEnd(2026, time.May), 50, 0, 0) // May is over on 15 June
	healthy := rig.product(t, product.Spec{DosageForm: "Tablet", ReorderLevel: 10})
	rig.batch(t, healthy, monthEnd(2027, time.June), 50, 0, 0)

	scan := adapters.NewAlertScanRepository(repoFixture(t), pg.NewTransactor(repoFixture(t)))
	got, err := scan.ListProductsBelowReorder(t.Context(), uuid.MustParse(rig.tid.String()), w.MinSellable)
	require.NoError(t, err)
	require.Len(t, got, 1, "only the product whose units are all expired is below its level")
	require.Equal(t, string(onlyExpired), got[0].ProductID.String())
	require.Zero(t, got[0].StockOnHand)
}

// Review G2 mutant: held-units CHECK. The database itself refuses reserved + quarantined above on hand.
func TestBatchesTable_RefusesMoreHeldUnitsThanOnHand(t *testing.T) {
	t.Parallel()
	rig := newStockRig(t)
	p := rig.product(t, product.Spec{DosageForm: "Tablet"})
	rig.batch(t, p, monthEnd(2027, time.June), 10, 6, 0)
	err := rig.onTenant(t, func(q *ownerseed.Queries) error {
		return q.QuarantineBatchesOfProduct(rig.ctx, ownerseed.QuarantineBatchesOfProductParams{Quantity: 5, ProductID: string(p)})
	})
	require.ErrorContains(t, err, "chk_batches_held_le_onhand")
}

// Review G2 mutant: month-end CHECK. The database itself refuses an expiry that is not a month end.
func TestBatchesTable_RefusesAnExpiryThatIsNotAMonthEnd(t *testing.T) {
	t.Parallel()
	rig := newStockRig(t)
	p := rig.product(t, product.Spec{DosageForm: "Tablet"})
	rig.batch(t, p, monthEnd(2027, time.June), 10, 0, 0)
	err := rig.onTenant(t, func(q *ownerseed.Queries) error {
		return q.SetExpiryOfBatchesOfProduct(rig.ctx, ownerseed.SetExpiryOfBatchesOfProductParams{
			Expiry: pgtype.Date{Time: time.Date(2027, time.June, 15, 0, 0, 0, 0, time.UTC), Valid: true}, ProductID: string(p)})
	})
	require.ErrorContains(t, err, "chk_batches_expiry_is_month_end")
}

// onTenant runs one write under the rig tenant scope (RLS applies as on the request path).
func (r *stockRig) onTenant(t *testing.T, write func(q *ownerseed.Queries) error) error {
	t.Helper()
	tx, err := repoFixture(t).Begin(r.ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(context.WithoutCancel(r.ctx)) }()
	rlstest.SetSessionTenant(t, r.ctx, tx, tenancy.ID(r.tid.String()))
	return write(ownerseed.New(tx))
}

// ADR 0073 (review G2j M1): an INACTIVE product raises no reorder alert (its stock may still expire,
// so the expiry scan keeps it, but nobody reorders what is no longer sold). Mutant: the reorder
// query's `p.is_active` filter replaced by true.
func TestAlertScan_ReorderSkipsAnInactiveProduct(t *testing.T) {
	t.Parallel()
	rig := newStockRig(t)
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	w := windowAt(now, 0)
	active := rig.product(t, product.Spec{DosageForm: "Tablet", ReorderLevel: 10})
	inactive := rig.product(t, product.Spec{DosageForm: "Tablet", ReorderLevel: 10})
	require.NoError(t, rig.products.UpdateByID(rig.ctx, rig.tid, inactive, func(p *product.Product) (bool, error) {
		return true, p.Deactivate(rig.actor, now)
	}))

	scan := adapters.NewAlertScanRepository(repoFixture(t), pg.NewTransactor(repoFixture(t)))
	got, err := scan.ListProductsBelowReorder(t.Context(), uuid.MustParse(rig.tid.String()), w.MinSellable)
	require.NoError(t, err)
	require.Len(t, got, 1, "only the active product below its level is alerted")
	require.Equal(t, string(active), got[0].ProductID.String())
}
