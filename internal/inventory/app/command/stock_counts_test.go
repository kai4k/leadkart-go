package command_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/app/policytest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockcount"
)

type fakeCounts struct {
	c       *stockcount.Count
	stocked []batch.ID
}

func (f *fakeCounts) StockedBatchIDs(context.Context, tenancy.ID, int) ([]batch.ID, error) {
	return f.stocked, nil
}

func (f *fakeCounts) Add(_ context.Context, c *stockcount.Count) error { f.c = c; return nil }

func (f *fakeCounts) UpdateByID(_ context.Context, _ tenancy.ID, id stockcount.ID, fn func(*stockcount.Count) (bool, error)) error {
	if f.c == nil || f.c.ID() != id {
		return stockcount.ErrNotFound
	}
	draft := stockcount.UnmarshalCountFromDB(f.c.Snapshot())
	save, err := fn(draft)
	if err == nil && save {
		f.c = draft
	}
	return err
}

func TestStockCount_PostsTheCountedDifferenceKeepingLaterMovement(t *testing.T) {
	t.Parallel()
	batches, movements, counts := newFakeBatchRepo(), newFakeMovementRepo(), &fakeCounts{}
	tid, counter, approver := newTenantID(t), newMembershipID(t), newMembershipID(t)
	p := seedProduct(t, newFakeProductRepo(), tid, counter, "CNT")
	b := seedBatch(t, batches, p, counter, "LOT-CNT")
	require.NoError(t, b.ApplyMovement(batch.MovementInbound, 100, fixedNow, fixedNow))
	counts.stocked = []batch.ID{b.ID()}
	now := func() time.Time { return fixedNow }

	id, err := command.NewStartStockCountHandler(counts, counts, now, func() stockcount.ID { return "count-1" }).
		Handle(t.Context(), command.StartStockCountCommand{TenantID: tid, ActorID: counter})
	require.NoError(t, err)
	require.NoError(t, command.NewEnterStockCountHandler(&fakeUoW{}, counts, batches).Handle(t.Context(), command.EnterStockCountCommand{
		TenantID: tid, ActorID: counter, ID: id, Entries: []command.CountEntry{{BatchID: b.ID(), Counted: 97}},
	}))
	// 10 leave after the count: the shortage of 3 is posted, not the shelf figure of 97.
	require.NoError(t, b.ApplyMovement(batch.MovementOutbound, 10, fixedNow, fixedNow))

	decide := command.NewDecideStockCountHandler(&fakeUoW{}, counts, batches, movements, policytest.Default(), now, testNewMovementID)
	do := func(d command.StockCountDecision, actor string) error {
		cmd := command.DecideStockCountCommand{TenantID: tid, ActorID: counter, ID: id, Decision: d}
		if actor != "" {
			cmd.ActorID = approver
		}
		return decide.Handle(t.Context(), cmd)
	}
	require.NoError(t, do(command.SubmitStockCount, ""))
	require.ErrorIs(t, do(command.PostStockCount, ""), stockcount.ErrOwnCount)
	require.Empty(t, movements.Movements)
	require.NoError(t, do(command.PostStockCount, "approver"))
	require.Len(t, movements.Movements, 1)
	for _, m := range movements.Movements {
		require.Equal(t, int64(-3), m.Quantity())
		require.Equal(t, int64(87), m.QuantityOnHandAfter())
	}
}
