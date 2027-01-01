//go:build integration

// arch-test:no-timeout-needed — the shared repo fixture bounds the start of Postgres.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// A block is saved with its reason by both update paths' load, keeps the batch's units out of what may
// be sold (the picker's list and the product's sellable stock) and makes an order's hold on it unsellable;
// an unblock undoes all of it.
//
// SQL-contract: ListFefoForProduct, the sellable CASEs, CountUnsellableBatchesHeldByOrder.
func TestBatchRepository_BlockedBatchIsStoredAndNeverSells(t *testing.T) {
	t.Parallel()
	rig := newStockRig(t)
	pool := repoFixture(t)
	pid := rig.product(t, product.Spec{DosageForm: "Tablet"})
	id := rig.batch(t, pid, monthEnd(2030, time.June), 10, 4, 0)
	w := windowAt(fixedNow, 1)
	order := uuid.NewString()
	held, err := rig.batches.GetByID(rig.ctx, rig.tid, id)
	require.NoError(t, err)
	rig.hold(t, held, order, batch.MovementReservation, 4)
	movements := adapters.NewStockMovementRepository(pool, pg.NewTransactor(pool))
	reader := adapters.NewProductReader(pool, pg.NewTransactor(pool))

	check := func(blocked bool, reason string, fefoLen int, sellable, unsellable, heldUnsellable int64) {
		t.Helper()
		got, err := rig.batches.GetByID(rig.ctx, rig.tid, id)
		require.NoError(t, err)
		require.Equal(t, blocked, got.IsBlocked())
		require.Equal(t, reason, got.BlockReason())
		fefo, err := rig.batches.ListFefoForProduct(rig.ctx, rig.tid, pid, w.MinSellable)
		require.NoError(t, err)
		require.Len(t, fefo, fefoLen)
		v, err := reader.GetProduct(rig.ctx, rig.tid, pid, w)
		require.NoError(t, err)
		require.Equal(t, sellable, v.StockAvailable)
		require.Equal(t, unsellable, v.StockUnsellable)
		n, err := movements.CountUnsellableBatchesHeldByOrder(rig.ctx, rig.tid, order, w.MinSellable)
		require.NoError(t, err)
		require.Equal(t, heldUnsellable, n)
	}
	check(false, "", 1, 6, 0, 0)

	require.NoError(t, rig.batches.UpdateByID(rig.ctx, rig.tid, id, func(b *batch.Batch) (bool, error) {
		return true, b.Block(rig.actor, "maker recall", fixedNow)
	}))
	check(true, "maker recall", 0, 0, 6, 1)

	// A many-batch write of the same batch keeps the block.
	require.NoError(t, rig.batches.UpdateByIDs(rig.ctx, rig.tid, []batch.ID{id}, func(b *batch.Batch) (bool, error) {
		return true, b.ApplyMovement(batch.MovementRelease, 1, fixedNow, fixedNow)
	}))
	check(true, "maker recall", 0, 0, 7, 1)

	require.NoError(t, rig.batches.UpdateByID(rig.ctx, rig.tid, id, func(b *batch.Batch) (bool, error) {
		return true, b.Unblock(rig.actor, "cleared", fixedNow)
	}))
	check(false, "", 1, 7, 0, 0)
}
