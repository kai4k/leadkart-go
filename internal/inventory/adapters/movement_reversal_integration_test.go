//go:build integration

// SQL-CONTRACT COVERAGE for this file (ADR 0062): reversing a stock movement and a posted count, against
// real Postgres under RLS.
//
// arch-test:no-timeout-needed — per-test clone database + pgxpool conn
//   timeouts + package-level `task ci:test:int -timeout=15m` bound execution.
//

package adapters_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/app/policytest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockchange"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockcount"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
)

func newRowID[T ~string]() T { return T(ids.NewV7().String()) }

func TestStockMovementReversal_StoresEachReversalOnce(t *testing.T) {
	t.Parallel()
	p := repoFixture(t)
	tx := pg.NewTransactor(p)
	batches := adapters.NewBatchRepository(p, tx)
	movements := adapters.NewStockMovementRepository(p, tx)
	changes, changeReader := adapters.NewStockChangeRepository(p, tx), adapters.NewStockChangeReader(p, tx)
	tid, other := seedTenant(t, p), seedTenant(t, p)
	ctx := tenantCtx(t, tid)
	_, seeded := seedProductWithBatches(t, tid, "REV-1", 0, 90,
		stockSeed{expiry: time.Date(2028, 1, 31, 0, 0, 0, 0, time.UTC), onHand: 10})
	bid := batch.ID(seeded[0])
	now := func() time.Time { return fixedNow }
	asker, approver := newMember(), newMember()

	logMovement := command.NewLogStockMovementHandler(tx, batches, movements, policytest.Default(), now, newRowID[stockmovement.ID])
	reverse := command.NewReverseStockMovementHandler(tx, batches, movements, changes, policytest.Default(), now,
		newRowID[stockmovement.ID], newRowID[stockchange.ID])
	request := command.NewRequestStockChangeHandler(batches, changes, now, newRowID[stockchange.ID])
	decide := command.NewDecideStockChangeHandler(tx, changes, batches, movements, policytest.Default(), now, newRowID[stockmovement.ID])
	approve := func(id stockchange.ID) {
		require.NoError(t, decide.Handle(ctx, command.DecideStockChangeCommand{TenantID: tid, ActorID: approver, ID: id, Decision: command.ApproveStockChange}))
	}
	ledger := func() []*stockmovement.Movement {
		page, err := movements.ListByBatchPage(ctx, tid, bid, stockmovement.PageRequest{PageSize: 50})
		require.NoError(t, err)
		return page.Items
	}

	// A quarantine is undone at once and points back at itself only once.
	held, err := logMovement.Handle(ctx, command.LogStockMovementCommand{
		TenantID: tid, BatchID: bid, ActorMembershipID: asker, Type: batch.MovementQuarantine, Quantity: 3, Reason: "wet carton",
	})
	require.NoError(t, err)
	stored, err := movements.GetByID(ctx, tid, held.MovementID)
	require.NoError(t, err)
	require.NoError(t, stored.CheckReversible(), "the row remembers that a person made it")
	undone, err := reverse.Handle(ctx, command.ReverseStockMovementCommand{TenantID: tid, ActorID: asker, MovementID: held.MovementID, Reason: "dry after all"})
	require.NoError(t, err)
	back, err := movements.GetByID(ctx, tid, undone.MovementID)
	require.NoError(t, err)
	require.Equal(t, held.MovementID, back.ReversesMovementID())
	got, err := movements.ListReversed(ctx, tid, []stockmovement.ID{held.MovementID})
	require.NoError(t, err)
	require.True(t, got[held.MovementID])
	got, err = movements.ListReversed(tenantCtx(t, other), other, []stockmovement.ID{held.MovementID})
	require.NoError(t, err)
	require.Empty(t, got, "another company sees nothing")
	_, err = reverse.Handle(ctx, command.ReverseStockMovementCommand{TenantID: tid, ActorID: asker, MovementID: held.MovementID, Reason: "again"})
	require.ErrorIs(t, err, stockmovement.ErrAlreadyReversed)

	// Stock taken out goes back only after a second member approves.
	out, err := request.Handle(ctx, command.RequestStockChangeCommand{
		TenantID: tid, ActorID: asker, BatchID: bid, Type: batch.MovementOutbound, Quantity: 4, Reason: "sample",
	})
	require.NoError(t, err)
	approve(out)
	v, err := changeReader.Get(ctx, tid, out)
	require.NoError(t, err)
	require.True(t, v.Reversible)
	var outMovement stockmovement.ID
	for _, m := range ledger() {
		if m.Type() == batch.MovementOutbound {
			outMovement = m.ID()
		}
	}
	asked, err := reverse.Handle(ctx, command.ReverseStockMovementCommand{TenantID: tid, ActorID: asker, MovementID: outMovement, Reason: "sample came back"})
	require.NoError(t, err)
	v, err = changeReader.Get(ctx, tid, out)
	require.NoError(t, err)
	require.False(t, v.Reversible, "a reversal is waiting")
	waiting, err := movements.UndoneMovements(ctx, tid, []string{outMovement.String()})
	require.NoError(t, err)
	require.True(t, waiting[outMovement.String()])
	_, err = reverse.Handle(ctx, command.ReverseStockMovementCommand{TenantID: tid, ActorID: asker, MovementID: outMovement, Reason: "again"})
	require.ErrorIs(t, err, stockmovement.ErrAlreadyReversed)
	queued, err := changeReader.Get(ctx, tid, asked.RequestID)
	require.NoError(t, err)
	require.NotNil(t, queued.Reverses)
	require.Equal(t, outMovement.String(), queued.Reverses.MovementID)
	require.Equal(t, string(batch.MovementOutbound), queued.Reverses.Type)
	require.Equal(t, int64(-4), queued.Reverses.Quantity)
	approve(asked.RequestID)
	b, err := batches.GetByID(ctx, tid, bid)
	require.NoError(t, err)
	require.Equal(t, int64(10), b.QuantityOnHand())
	queue, err := changeReader.Queue(ctx, tid, newMember().String(), pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Empty(t, queue)

	// A posted count is taken back one request per adjustment.
	counts, countReader := adapters.NewStockCountRepository(p, tx), adapters.NewStockCountReader(p, tx)
	count, err := stockcount.New(newRowID[stockcount.ID](), tid, asker, []batch.ID{bid}, fixedNow)
	require.NoError(t, err)
	require.NoError(t, counts.Add(ctx, count))
	require.NoError(t, counts.UpdateByID(ctx, tid, count.ID(), func(c *stockcount.Count) (bool, error) {
		if err := c.Record(asker, bid, 10, 7); err != nil {
			return false, err
		}
		return true, c.Submit(asker, fixedNow)
	}))
	post := command.NewDecideStockCountHandler(tx, counts, batches, movements, policytest.Default(), now, newRowID[stockmovement.ID])
	require.NoError(t, post.Handle(ctx, command.DecideStockCountCommand{TenantID: tid, ActorID: approver, ID: count.ID(), Decision: command.PostStockCount}))
	cv, err := countReader.Get(ctx, tid, count.ID())
	require.NoError(t, err)
	require.True(t, cv.Reversible)
	reverseCount := command.NewReverseStockCountHandler(tx, counts, movements, changes, now, newRowID[stockchange.ID])
	requested, err := reverseCount.Handle(ctx, command.ReverseStockCountCommand{TenantID: tid, ActorID: asker, ID: count.ID(), Reason: "counted the wrong shelf"})
	require.NoError(t, err)
	require.Len(t, requested.RequestIDs, 1)
	_, err = reverseCount.Handle(ctx, command.ReverseStockCountCommand{TenantID: tid, ActorID: asker, ID: count.ID(), Reason: "again"})
	require.ErrorIs(t, err, stockmovement.ErrAlreadyReversed)
	listed, err := countReader.List(ctx, tid, stockcount.Posted, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Len(t, listed, 1)
	require.False(t, listed[0].Reversible)
	approve(requested.RequestIDs[0])
	b, err = batches.GetByID(ctx, tid, bid)
	require.NoError(t, err)
	require.Equal(t, int64(10), b.QuantityOnHand())
}
