package command_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/app/policytest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch/batchtest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockchange"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockcount"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement/stockmovementtest"
)

type manyChanges map[stockchange.ID]*stockchange.Change

func (m manyChanges) Add(_ context.Context, c *stockchange.Change) error {
	for _, other := range m {
		s := other.Snapshot()
		if reverses := c.Snapshot().ReversesMovementID; reverses != "" && s.ReversesMovementID == reverses && s.State == stockchange.Pending {
			return stockmovement.ErrAlreadyReversed
		}
	}
	m[c.ID()] = c
	return nil
}

func (m manyChanges) UpdateByID(_ context.Context, _ tenancy.ID, id stockchange.ID, fn func(*stockchange.Change) (bool, error)) error {
	c := m[id]
	if c == nil {
		return stockchange.ErrNotFound
	}
	draft := stockchange.UnmarshalChangeFromDB(c.Snapshot())
	save, err := fn(draft)
	if err == nil && save {
		m[id] = draft
	}
	return err
}

type reversing struct {
	t         *testing.T
	batches   *batchtest.FakeRepository
	movements *stockmovementtest.FakeRepository
	changes   manyChanges
	counts    *fakeCounts
	tid       tenancy.ID
	actor     memberid.ID
}

func newReversing(t *testing.T) reversing {
	t.Helper()
	return reversing{t: t, batches: newFakeBatchRepo(), movements: newFakeMovementRepo(), changes: manyChanges{},
		counts: &fakeCounts{}, tid: newTenantID(t), actor: newMembershipID(t)}
}

func (r reversing) now() time.Time { return fixedNow }

func (r reversing) nextChange() func() stockchange.ID {
	return func() stockchange.ID { return stockchange.ID(newMembershipID(r.t).String()) }
}

func (r reversing) reverse(id stockmovement.ID) (command.ReverseStockMovementResult, error) {
	return command.NewReverseStockMovementHandler(&fakeUoW{}, r.batches, r.movements, r.changes, policytest.Default(), r.now, testNewMovementID, r.nextChange()).
		Handle(r.t.Context(), command.ReverseStockMovementCommand{TenantID: r.tid, ActorID: r.actor, MovementID: id, Reason: "entered twice"})
}

func (r reversing) approve(id stockchange.ID) error {
	return command.NewDecideStockChangeHandler(&fakeUoW{}, r.changes, r.batches, r.movements, policytest.Default(), r.now, testNewMovementID).
		Handle(r.t.Context(), command.DecideStockChangeCommand{Decision: command.ApproveStockChange, TenantID: r.tid, ActorID: newMembershipID(r.t), ID: id})
}

func (r reversing) request(b batch.ID, mt batch.MovementType, qty int64, target batch.ID) {
	r.t.Helper()
	id, err := command.NewRequestStockChangeHandler(r.batches, r.changes, r.now, r.nextChange()).
		Handle(r.t.Context(), command.RequestStockChangeCommand{TenantID: r.tid, ActorID: r.actor, BatchID: b, Type: mt, Quantity: qty, Reason: "x", TargetBatchID: target})
	require.NoError(r.t, err)
	require.NoError(r.t, r.approve(id))
}

func (r reversing) only(mt batch.MovementType) *stockmovement.Movement {
	r.t.Helper()
	var found []*stockmovement.Movement
	for _, m := range r.movements.Movements {
		if m.Type() == mt {
			found = append(found, m)
		}
	}
	require.Len(r.t, found, 1, "movements of type %s", mt)
	return found[0]
}

func (r reversing) batch(lot string, onHand int64) *batch.Batch {
	r.t.Helper()
	p := seedProduct(r.t, newFakeProductRepo(), r.tid, r.actor, lot)
	b := seedBatch(r.t, r.batches, p, r.actor, lot)
	if onHand > 0 {
		require.NoError(r.t, b.ApplyMovement(batch.MovementInbound, onHand, fixedNow, fixedNow))
	}
	return b
}

func TestReverseStockMovement_ApprovedChangeNeedsApprovalAndHappensOnce(t *testing.T) {
	t.Parallel()
	r := newReversing(t)
	b := r.batch("LOT-WO", 10)
	require.NoError(t, b.ApplyMovement(batch.MovementQuarantine, 3, fixedNow, fixedNow))
	r.request(b.ID(), batch.MovementWriteOff, 3, "")
	original := r.only(batch.MovementWriteOff)

	got, err := r.reverse(original.ID())
	require.NoError(t, err)
	require.Empty(t, got.MovementID)
	require.EqualValues(t, 7, b.QuantityOnHand())
	_, err = r.reverse(original.ID())
	require.ErrorIs(t, err, stockmovement.ErrAlreadyReversed, "a pending request counts")

	require.NoError(t, r.approve(got.RequestID))
	require.EqualValues(t, 10, b.QuantityOnHand())
	require.EqualValues(t, 3, b.QuantityQuarantined(), "written-off units come back held")
	require.Equal(t, original.ID(), r.only(batch.MovementReversal).ReversesMovementID())
}

func TestReverseStockMovement_ManualQuarantineIsReleasedAtOnce(t *testing.T) {
	t.Parallel()
	r := newReversing(t)
	b := r.batch("LOT-QT", 10)
	direct := command.NewLogStockMovementHandler(&fakeUoW{}, r.batches, r.movements, policytest.Default(), r.now, testNewMovementID)
	out, err := direct.Handle(t.Context(), command.LogStockMovementCommand{TenantID: r.tid, BatchID: b.ID(), ActorMembershipID: r.actor,
		Type: batch.MovementQuarantine, Quantity: 4, Reason: "wet carton"})
	require.NoError(t, err)

	got, err := r.reverse(out.MovementID)
	require.NoError(t, err)
	require.Empty(t, got.RequestID)
	require.Zero(t, b.QuantityQuarantined())
	require.Equal(t, out.MovementID, r.only(batch.MovementReleaseQuarantine).ReversesMovementID())

	_, err = r.reverse(out.MovementID)
	require.ErrorIs(t, err, stockmovement.ErrAlreadyReversed)
	_, err = r.reverse(got.MovementID)
	require.ErrorIs(t, err, stockmovement.ErrNotReversible)
}

func TestReverseStockMovement_RebatchReturnsBothSides(t *testing.T) {
	t.Parallel()
	r := newReversing(t)
	p := seedProduct(t, newFakeProductRepo(), r.tid, r.actor, "SKU-RB")
	wrong := seedBatch(t, r.batches, p, r.actor, "LOT-W")
	right := seedBatch(t, r.batches, p, r.actor, "LOT-R")
	require.NoError(t, wrong.ApplyMovement(batch.MovementInbound, 10, fixedNow, fixedNow))
	r.request(wrong.ID(), stockchange.TypeRebatch, 10, right.ID())
	in := r.only(batch.MovementRebatchIn)
	_, err := r.reverse(in.ID())
	require.ErrorIs(t, err, stockmovement.ErrNotReversible, "the outgoing row takes the whole re-batch back")

	got, err := r.reverse(r.only(batch.MovementRebatchOut).ID())
	require.NoError(t, err)
	require.EqualValues(t, 0, wrong.QuantityOnHand(), "nothing moves before approval")
	require.NoError(t, r.approve(got.RequestID))
	require.EqualValues(t, 10, wrong.QuantityOnHand())
	require.Zero(t, right.QuantityOnHand())
}

func TestReverseStockCount_RequestsOneReversalPerPostedMovement(t *testing.T) {
	t.Parallel()
	r := newReversing(t)
	b := r.batch("LOT-CNT", 100)
	r.counts.stocked = []batch.ID{b.ID()}
	id, err := command.NewStartStockCountHandler(r.counts, r.counts, r.now, func() stockcount.ID { return "count-1" }).
		Handle(t.Context(), command.StartStockCountCommand{TenantID: r.tid, ActorID: r.actor})
	require.NoError(t, err)
	require.NoError(t, command.NewEnterStockCountHandler(&fakeUoW{}, r.counts, r.batches).Handle(t.Context(), command.EnterStockCountCommand{
		TenantID: r.tid, ActorID: r.actor, ID: id, Entries: []command.CountEntry{{BatchID: b.ID(), Counted: 97}}}))
	decide := command.NewDecideStockCountHandler(&fakeUoW{}, r.counts, r.batches, r.movements, policytest.Default(), r.now, testNewMovementID)
	require.NoError(t, decide.Handle(t.Context(), command.DecideStockCountCommand{TenantID: r.tid, ActorID: r.actor, ID: id, Decision: command.SubmitStockCount}))
	require.NoError(t, decide.Handle(t.Context(), command.DecideStockCountCommand{TenantID: r.tid, ActorID: newMembershipID(t), ID: id, Decision: command.PostStockCount}))

	reverse := command.NewReverseStockCountHandler(&fakeUoW{}, r.counts, r.movements, r.changes, r.now, r.nextChange())
	cmd := command.ReverseStockCountCommand{TenantID: r.tid, ActorID: r.actor, ID: id, Reason: "wrong rack counted"}
	result, err := reverse.Handle(t.Context(), cmd)
	require.NoError(t, err)
	require.Len(t, result.RequestIDs, 1)
	require.NoError(t, r.approve(result.RequestIDs[0]))
	require.EqualValues(t, 100, b.QuantityOnHand())

	_, err = reverse.Handle(t.Context(), cmd)
	require.ErrorIs(t, err, stockmovement.ErrAlreadyReversed)
}
