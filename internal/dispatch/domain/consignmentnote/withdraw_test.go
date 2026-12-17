package consignmentnote_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
)

// packedAt is the note's pack, t0; a reopen is at t1, a repack at t2.
var (
	t0 = fixedNow()
	t1 = t0.Add(time.Hour)
	t2 = t1.Add(time.Hour)
)

func packedNote(t *testing.T) *consignmentnote.ConsignmentNote {
	t.Helper()
	in := sampleNewInput(t)
	in.PackedAt = t0
	cn, err := consignmentnote.New(in)
	require.NoError(t, err)
	_ = cn.PullEvents()
	return cn
}

func repackAt(at time.Time) consignmentnote.Repack {
	return consignmentnote.Repack{CarrierName: "Delhivery", BoxCount: 5, WeightGrams: 9000, PackedAt: at}
}

// Apply credit plan 2 T8 (F7): the note stores the pack it serves. A reopen withdraws only a pending or dispatch_failed
// note of a pack before it; a note of a later pack is kept, and so is any note past dispatch.
func TestConsignmentNote_WithdrawOnlyANoteOfAnEarlierPack(t *testing.T) {
	t.Parallel()
	cn := packedNote(t)
	require.Equal(t, t0, cn.PackedAt())
	require.True(t, cn.Withdraw(t1))
	require.Equal(t, consignmentnote.StatusWithdrawn, cn.Status())
	require.Equal(t, t1, *cn.WithdrawnAt())
	require.False(t, cn.Withdraw(t1), "a redelivered reopen")
	require.Empty(t, cn.PullEvents(), "a withdraw is Dispatch's own: it publishes nothing")

	failed := packedNote(t)
	require.NoError(t, failed.RequestDispatch(newAttempt(), "DKT-1", membership.ID(ids.NewV7().String()), t0))
	_, err := failed.FailDispatch(failed.DispatchAttemptID(), consignmentnote.FailureCode("order_not_invoiced"), t0)
	require.NoError(t, err)
	require.True(t, failed.Withdraw(t1), "a dispatch_failed note")
	require.Equal(t, consignmentnote.StatusWithdrawn, failed.Status())
	require.Empty(t, failed.DispatchFailureCode(), "a withdrawn note is not dispatch_failed")

	later := packedNote(t)
	require.False(t, later.Withdraw(t0), "a reopen at the pack's own moment is not after it")
	require.False(t, later.Withdraw(t0.Add(-time.Minute)), "the note of a later pack is kept")
	require.Equal(t, consignmentnote.StatusPending, later.Status())

	sent := packedNote(t)
	require.NoError(t, sendOff(sent, "DKT-2", membership.ID(ids.NewV7().String()), t0))
	require.False(t, sent.Withdraw(t1), "a dispatched note is past withdrawing")
}

// A newer pack refreshes a pending, withdrawn or dispatch_failed note with its own carrier, boxes, weight, ETA and pack
// time; an older or equal pack (a redelivery) changes nothing.
func TestConsignmentNote_RepackRefreshesTheNote(t *testing.T) {
	t.Parallel()
	cn := packedNote(t)
	require.True(t, cn.Withdraw(t1))
	moved, err := cn.Repack(repackAt(t2))
	require.NoError(t, err)
	require.True(t, moved)
	require.Equal(t, consignmentnote.StatusPending, cn.Status())
	require.Equal(t, "Delhivery", cn.CarrierName())
	require.EqualValues(t, 5, cn.BoxCount())
	require.EqualValues(t, 9000, cn.WeightGrams())
	require.Nil(t, cn.ExpectedDeliveryAt())
	require.Equal(t, t2, cn.PackedAt())
	require.Nil(t, cn.WithdrawnAt())

	for _, at := range []time.Time{t2, t1, t0} {
		moved, err = cn.Repack(repackAt(at))
		require.NoError(t, err)
		require.False(t, moved, "a pack not newer than %s", at)
	}

	sent := packedNote(t)
	require.NoError(t, sendOff(sent, "DKT-3", membership.ID(ids.NewV7().String()), t0))
	moved, err = sent.Repack(repackAt(t2))
	require.NoError(t, err)
	require.False(t, moved, "a dispatched note is not repacked")

	bad := packedNote(t)
	_, err = bad.Repack(consignmentnote.Repack{CarrierName: "X", BoxCount: 0, WeightGrams: 1, PackedAt: t2})
	require.ErrorIs(t, err, consignmentnote.ErrInvalid)
	require.Equal(t, t0, bad.PackedAt())
}

// A withdrawn note is never dispatched (as a failed one is not); a cancelled order fails it.
func TestConsignmentNote_AWithdrawnNoteIsNotDispatchedAndFailsOnCancel(t *testing.T) {
	t.Parallel()
	actor := membership.ID(ids.NewV7().String())
	cn := packedNote(t)
	require.True(t, cn.Withdraw(t1))
	require.ErrorIs(t, cn.RequestDispatch(newAttempt(), "DKT-4", actor, t2), consignmentnote.ErrInvalidTransition)
	require.NoError(t, cn.CancelForOrder("customer withdrew", actor, t2))
	require.Equal(t, consignmentnote.StatusFailed, cn.Status())
}

// Task 8 re-review 2 (ruling): a newer pack of a dispatching note is recorded on the note, never applied while the
// attempt runs and never refused. A pack not newer than the note's, or not newer than the one recorded, is a no-op.
// When the attempt fails, ApplyPendingRepack makes the note serve the recorded pack; when it succeeds, the recorded
// pack stays on the dispatched note as a record.
func TestConsignmentNote_ANewerPackOfADispatchingNoteIsRecordedAndAppliedWhenTheAttemptFails(t *testing.T) {
	t.Parallel()
	by := membership.ID(ids.NewV7().String())
	cn := packedNote(t)
	require.NoError(t, cn.RequestDispatch(newAttempt(), "DKT-4", by, t0))
	_ = cn.PullEvents()
	p := repackAt(t2)
	p.By = by
	moved, err := cn.Repack(p)
	require.NoError(t, err)
	require.True(t, moved, "the pack is recorded")
	require.Equal(t, consignmentnote.StatusDispatching, cn.Status())
	require.Equal(t, t0, cn.PackedAt())
	require.Equal(t, "BlueDart", cn.CarrierName())
	require.Equal(t, t2, cn.PendingRepack().PackedAt)
	require.Equal(t, by, cn.PendingRepack().By)
	for _, at := range []time.Time{t2, t1, t0} {
		moved, err = cn.Repack(repackAt(at))
		require.NoError(t, err)
		require.False(t, moved, "a pack not newer than the one recorded (%s)", at)
	}
	require.Equal(t, t2, cn.PendingRepack().PackedAt)
	require.Empty(t, cn.PullEvents(), "recording a pack publishes nothing")

	applied, err := cn.ApplyPendingRepack()
	require.NoError(t, err)
	require.False(t, applied, "nothing is applied while the attempt runs")
	_, err = cn.FailDispatch(cn.DispatchAttemptID(), consignmentnote.FailureCode("order_not_invoiced"), t1)
	require.NoError(t, err)
	applied, err = cn.ApplyPendingRepack()
	require.NoError(t, err)
	require.True(t, applied)
	require.Equal(t, consignmentnote.StatusPending, cn.Status())
	require.Equal(t, t2, cn.PackedAt())
	require.Equal(t, "Delhivery", cn.CarrierName())
	require.Nil(t, cn.PendingRepack())

	sent := packedNote(t)
	attempt := newAttempt()
	require.NoError(t, sent.RequestDispatch(attempt, "DKT-5", by, t0))
	moved, err = sent.Repack(repackAt(t2))
	require.NoError(t, err)
	require.True(t, moved)
	require.True(t, sent.CompleteDispatch(attempt, t1))
	applied, err = sent.ApplyPendingRepack()
	require.NoError(t, err)
	require.False(t, applied, "a dispatched note is history")
	require.Equal(t, consignmentnote.StatusDispatched, sent.Status())
	require.Equal(t, t2, sent.PendingRepack().PackedAt, "the recorded pack stays readable")
}
