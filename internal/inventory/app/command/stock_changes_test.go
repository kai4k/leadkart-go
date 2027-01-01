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
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch/batchtest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockchange"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement/stockmovementtest"
)

type fakeChanges struct{ c *stockchange.Change }

func (f *fakeChanges) Add(_ context.Context, c *stockchange.Change) error { f.c = c; return nil }

func (f *fakeChanges) UpdateByID(_ context.Context, _ tenancy.ID, id stockchange.ID, fn func(*stockchange.Change) (bool, error)) error {
	if f.c == nil || f.c.ID() != id {
		return stockchange.ErrNotFound
	}
	draft := stockchange.UnmarshalChangeFromDB(f.c.Snapshot())
	save, err := fn(draft)
	if err == nil && save {
		f.c = draft
	}
	return err
}

// approved runs cmd the only way a write-off or adjustment can happen: requested by cmd's actor, approved
// by a second member.
func approved(t *testing.T, batches *batchtest.FakeRepository, movements *stockmovementtest.FakeRepository, cmd command.LogStockMovementCommand) error {
	t.Helper()
	changes := &fakeChanges{}
	now := func() time.Time { return fixedNow }
	id, err := command.NewRequestStockChangeHandler(batches, changes, now, func() stockchange.ID { return "change-1" }).
		Handle(t.Context(), command.RequestStockChangeCommand{
			TenantID: cmd.TenantID, ActorID: cmd.ActorMembershipID, BatchID: cmd.BatchID, Type: cmd.Type,
			Direction: cmd.Direction, Quantity: cmd.Quantity, Reason: cmd.Reason,
		})
	if err != nil {
		return err
	}
	return command.NewDecideStockChangeHandler(&fakeUoW{}, changes, batches, movements, policytest.Default(), now, testNewMovementID).
		Handle(t.Context(), command.DecideStockChangeCommand{Decision: command.ApproveStockChange, TenantID: cmd.TenantID, ActorID: newMembershipID(t), ID: id})
}

func TestStockChange_NothingMovesUntilASecondMemberApproves(t *testing.T) {
	t.Parallel()
	batches, movements, changes := newFakeBatchRepo(), newFakeMovementRepo(), &fakeChanges{}
	tid, actor := newTenantID(t), newMembershipID(t)
	p := seedProduct(t, newFakeProductRepo(), tid, actor, "CHG")
	b := seedBatch(t, batches, p, actor, "LOT-CHG")
	require.NoError(t, b.ApplyMovement(batch.MovementInbound, 100, fixedNow, fixedNow))
	now := func() time.Time { return fixedNow }

	direct := command.NewLogStockMovementHandler(&fakeUoW{}, batches, movements, policytest.Default(), now, testNewMovementID)
	_, err := direct.Handle(t.Context(), command.LogStockMovementCommand{
		TenantID: tid, BatchID: b.ID(), ActorMembershipID: actor, Type: batch.MovementAdjustment,
		Direction: batch.DirectionDown, Quantity: 30, Reason: "count",
	})
	require.ErrorIs(t, err, stockchange.ErrApprovalRequired)

	id, err := command.NewRequestStockChangeHandler(batches, changes, now, func() stockchange.ID { return "change-1" }).
		Handle(t.Context(), command.RequestStockChangeCommand{
			TenantID: tid, ActorID: actor, BatchID: b.ID(), Type: batch.MovementAdjustment,
			Direction: batch.DirectionDown, Quantity: 30, Reason: "count",
		})
	require.NoError(t, err)
	decide := command.NewDecideStockChangeHandler(&fakeUoW{}, changes, batches, movements, policytest.Default(), now, testNewMovementID)
	require.ErrorIs(t, decide.Handle(t.Context(), command.DecideStockChangeCommand{Decision: command.ApproveStockChange, TenantID: tid, ActorID: actor, ID: id}), stockchange.ErrOwnRequest)
	require.Empty(t, movements.Movements)

	require.NoError(t, decide.Handle(t.Context(), command.DecideStockChangeCommand{Decision: command.ApproveStockChange, TenantID: tid, ActorID: newMembershipID(t), ID: id}))
	require.Len(t, movements.Movements, 1)
	for _, m := range movements.Movements {
		require.Equal(t, int64(-30), m.Quantity())
		require.Equal(t, int64(70), m.QuantityOnHandAfter())
	}
}

// PBI-23: an approved re-batch moves the units to the other batch and leaves a movement on each.
func TestStockChange_RebatchMovesStockToTheOtherBatch(t *testing.T) {
	t.Parallel()
	batches, movements := newFakeBatchRepo(), newFakeMovementRepo()
	tid, actor := newTenantID(t), newMembershipID(t)
	products := newFakeProductRepo()
	p := seedProduct(t, products, tid, actor, "RBT")
	wrong := seedBatch(t, batches, p, actor, "LOT-WRONG")
	right := seedBatch(t, batches, p, actor, "LOT-RIGHT")
	require.NoError(t, wrong.ApplyMovement(batch.MovementInbound, 10, fixedNow, fixedNow))

	changes := &fakeChanges{}
	now := func() time.Time { return fixedNow }
	ask := command.NewRequestStockChangeHandler(batches, changes, now, func() stockchange.ID { return "change-1" })
	id, err := ask.Handle(t.Context(), command.RequestStockChangeCommand{TenantID: tid, ActorID: actor, BatchID: wrong.ID(),
		Type: stockchange.TypeRebatch, TargetBatchID: right.ID(), Quantity: 10, Reason: "wrong batch"})
	require.NoError(t, err)
	require.Empty(t, movements.Movements)
	require.NoError(t, command.NewDecideStockChangeHandler(&fakeUoW{}, changes, batches, movements, policytest.Default(), now, testNewMovementID).
		Handle(t.Context(), command.DecideStockChangeCommand{Decision: command.ApproveStockChange, TenantID: tid, ActorID: newMembershipID(t), ID: id}))
	require.Zero(t, wrong.QuantityOnHand())
	require.EqualValues(t, 10, right.QuantityOnHand())
	require.Len(t, movements.Movements, 2)
}

// PBI-94: stock does not go in or out by hand until a second member approves it.
func TestStockChange_ManualStockInAndOutNeedASecondMember(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name               string
		movement           batch.MovementType
		wantLedger, onHand int64
	}{
		{"stock in", batch.MovementInbound, 30, 130},
		{"stock out", batch.MovementOutbound, -30, 70},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			batches, movements := newFakeBatchRepo(), newFakeMovementRepo()
			tid, actor := newTenantID(t), newMembershipID(t)
			p := seedProduct(t, newFakeProductRepo(), tid, actor, "INOUT")
			b := seedBatch(t, batches, p, actor, "LOT-INOUT")
			require.NoError(t, b.ApplyMovement(batch.MovementInbound, 100, fixedNow, fixedNow))
			cmd := command.LogStockMovementCommand{TenantID: tid, BatchID: b.ID(), ActorMembershipID: actor,
				Type: tc.movement, Quantity: 30, Reason: "found on the shelf"}

			direct := command.NewLogStockMovementHandler(&fakeUoW{}, batches, movements, policytest.Default(), func() time.Time { return fixedNow }, testNewMovementID)
			_, err := direct.Handle(t.Context(), cmd)
			require.ErrorIs(t, err, stockchange.ErrApprovalRequired)
			require.Empty(t, movements.Movements)

			require.NoError(t, approved(t, batches, movements, cmd))
			require.Len(t, movements.Movements, 1)
			for _, m := range movements.Movements {
				require.Equal(t, tc.wantLedger, m.Quantity())
				require.Equal(t, tc.onHand, m.QuantityOnHandAfter())
			}
		})
	}
}
