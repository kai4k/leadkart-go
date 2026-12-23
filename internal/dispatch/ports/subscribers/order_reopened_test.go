package subscribers_test

import (
	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote/consignmentnotetest"
	"github.com/leadkart/leadkart-go/internal/dispatch/ports/subscribers"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
	"github.com/stretchr/testify/require"
	"slices"
	"testing"
	"time"
)

// reopenRig is one order's note path: the pack's ingestor and the reopen's subscriber over the same fakes.
type reopenRig struct {
	notes    *consignmentnotetest.FakeRepository
	packed   *subscribers.OrderPackedIngestor
	reopened *subscribers.OrderReopenedSubscriber
	outcome  *subscribers.DispatchOutcomeSubscriber
	cancel   *subscribers.OrderCancelledSubscriber
	lock     *consignmentnotetest.FakeOrderNotesLocker
	tid      tenancy.ID
	orderID  consignmentnote.OrderID
}

func newReopenRig(t *testing.T) *reopenRig {
	t.Helper()
	notes, reopens, lock := consignmentnotetest.NewFakeRepository(), consignmentnotetest.NewFakeReopenRepository(), &consignmentnotetest.FakeOrderNotesLocker{}
	cancellations := consignmentnotetest.NewFakeCancellationRepository()
	return &reopenRig{
		notes: notes, tid: tenancy.ID(ids.NewV7().String()), orderID: consignmentnote.OrderID(ids.NewV7().String()),
		packed: subscribers.NewOrderPackedIngestor(command.NewCreateConsignmentNoteHandler(fakeUoW{}, notes, lock, reopens, cancellations, fixedNow,
			func() consignmentnote.ID { return consignmentnote.ID(ids.NewV7().String()) })),
		reopened: subscribers.NewOrderReopenedSubscriber(command.NewWithdrawForReopenHandler(fakeUoW{}, notes, lock, reopens)),
		outcome: subscribers.NewDispatchOutcomeSubscriber(command.NewCompleteDispatchHandler(notes, fixedNow),
			command.NewFailDispatchHandler(fakeUoW{}, notes, lock, reopens, fixedNow)),
		cancel: subscribers.NewOrderCancelledSubscriber(command.NewCancelForOrderHandler(fakeUoW{}, notes, lock, cancellations, fixedNow), silentLog()),
		lock:   lock,
	}
}

func (r *reopenRig) pack(t *testing.T, at time.Time, carrier string) {
	t.Helper()
	require.NoError(t, r.packAt(t, at, carrier))
}

// packAt delivers the order_packed of the order at at, by carrier, and returns the subscriber's answer (an error is a
// retry).
func (r *reopenRig) packAt(t *testing.T, at time.Time, carrier string) error {
	t.Helper()
	evt := validEvent(r.tid.String(), r.orderID.String())
	evt.PackedAtUTC, evt.CarrierName = at, carrier
	return r.packed.Handle(t.Context(), &evt)
}

func (r *reopenRig) reopen(t *testing.T, at time.Time, prior string) {
	t.Helper()
	require.NoError(t, r.reopened.Handle(t.Context(), &ordersevents.OrderReopenedV1{
		TenantIDClaim: uuid.MustParse(r.tid.String()), OrderID: r.orderID.String(), ReservationRequestID: ids.NewV7().String(),
		ReleaseRequestID: ids.NewV7().String(), PriorState: prior, Reason: "token_withdrawn", ByMembershipID: ids.NewV7().String(), ReopenedAtUTC: at,
	}))
}

func (r *reopenRig) note(t *testing.T) *consignmentnote.ConsignmentNote {
	t.Helper()
	cn, err := r.notes.GetByOrderID(t.Context(), r.tid, r.orderID)
	require.NoError(t, err)
	return cn
}

// Apply credit plan 2 T8: a packed order sent back to quotation withdraws its pending (or dispatch_failed) note; a
// confirmed order had no note, so its reopen changes nothing; a redelivered reopen changes nothing.
func TestWithdrawOnOrderReopened(t *testing.T) {
	t.Parallel()
	packedAt := fixedNow().Add(-time.Hour)

	t.Run("pending becomes withdrawn, redelivered changes nothing", func(t *testing.T) {
		t.Parallel()
		r := newReopenRig(t)
		r.pack(t, packedAt, "BlueDart")
		r.reopen(t, fixedNow(), "packed")
		cn := r.note(t)
		require.Equal(t, consignmentnote.StatusWithdrawn, cn.Status())
		require.Equal(t, fixedNow(), *cn.WithdrawnAt())
		r.reopen(t, fixedNow(), "packed")
		require.Equal(t, consignmentnote.StatusWithdrawn, r.note(t).Status())
		require.Equal(t, fixedNow(), *r.note(t).WithdrawnAt())
	})

	t.Run("dispatch_failed becomes withdrawn", func(t *testing.T) {
		t.Parallel()
		r := newReopenRig(t)
		r.pack(t, packedAt, "BlueDart")
		cn := r.note(t)
		require.NoError(t, cn.RequestDispatch(ids.NewV7().String(), "DKT-1", cn.CreatedByMembershipID(), packedAt))
		_, err := cn.FailDispatch(cn.DispatchAttemptID(), consignmentnote.FailureOrderNotInvoiced, packedAt)
		require.NoError(t, err)
		require.Equal(t, consignmentnote.StatusDispatchFailed, r.note(t).Status(), "the note was dispatch_failed before the reopen")
		r.reopen(t, fixedNow(), "packed")
		require.Equal(t, consignmentnote.StatusWithdrawn, r.note(t).Status())
	})

	t.Run("a confirmed order's reopen is a no-op", func(t *testing.T) {
		t.Parallel()
		r := newReopenRig(t)
		r.reopen(t, fixedNow(), "confirmed")
		_, err := r.notes.GetByOrderID(t.Context(), r.tid, r.orderID)
		require.ErrorIs(t, err, consignmentnote.ErrNotFound)
		r.pack(t, fixedNow().Add(time.Hour), "BlueDart")
		require.Equal(t, consignmentnote.StatusPending, r.note(t).Status(), "a confirmed order's reopen records nothing a later pack meets")
	})
}

// F7: the reopen at t1 and the repack at t2 reach Dispatch in either order. The repack refreshed the note first; the
// late withdraw finds a note of a later pack and keeps it pending with the t2 pack.
func TestWithdrawOnOrderReopened_AfterTheRepackKeepsTheNote(t *testing.T) {
	t.Parallel()
	t0, t1, t2 := fixedNow().Add(-2*time.Hour), fixedNow().Add(-time.Hour), fixedNow()
	r := newReopenRig(t)
	r.pack(t, t0, "BlueDart")
	r.pack(t, t2, "Delhivery") // the repack's create, before the reopen's withdraw
	r.reopen(t, t1, "packed")  // late
	cn := r.note(t)
	require.Equal(t, consignmentnote.StatusPending, cn.Status())
	require.Equal(t, t2, cn.PackedAt())
	require.Equal(t, "Delhivery", cn.CarrierName())
	require.Nil(t, cn.WithdrawnAt())
}

// A withdrawn note's order cancelled while back at quotation (prior state quotation_approved) fails the note too.
func TestOrderCancelled_FailsAWithdrawnNote(t *testing.T) {
	t.Parallel()
	r := newReopenRig(t)
	r.pack(t, fixedNow().Add(-time.Hour), "BlueDart")
	r.reopen(t, fixedNow(), "packed")
	require.NoError(t, r.cancel.Handle(t.Context(), cancelledEvent(r.tid.String(), r.orderID.String(), "quotation_approved")))
	require.Equal(t, consignmentnote.StatusFailed, r.note(t).Status())
}

// Task 8 review important 1 (F7, a third interleaving): the order is packed at t0, reopened at t1, packed again at t2 and
// reopened again at t3, and the t3 withdraw reaches Dispatch before the t2 create. The withdraw finds the note already
// withdrawn and records t3; the late t2 pack refreshes the note, then meets the recorded t3 reopen: the note ends
// withdrawn at t3, serving the t2 pack, never pending for an order back at quotation. The t4 pack makes it pending.
func TestCreateConsignmentNote_RepackOlderThanALaterReopenLandsWithdrawn(t *testing.T) {
	t.Parallel()
	t0 := fixedNow().Add(-4 * time.Hour)
	t1, t2, t3, t4 := t0.Add(time.Hour), t0.Add(2*time.Hour), t0.Add(3*time.Hour), t0.Add(4*time.Hour)
	r := newReopenRig(t)
	r.pack(t, t0, "BlueDart")
	r.reopen(t, t1, "packed")
	require.Equal(t, consignmentnote.StatusWithdrawn, r.note(t).Status())
	r.reopen(t, t3, "packed")  // the second reopen's withdraw, before the t2 create
	r.pack(t, t2, "Delhivery") // late
	cn := r.note(t)
	require.Equal(t, consignmentnote.StatusWithdrawn, cn.Status(), "the late t2 pack must not revive a note the t3 reopen withdrew")
	require.Equal(t, t3, *cn.WithdrawnAt())
	require.Equal(t, t2, cn.PackedAt(), "the note serves the t2 pack, withdrawn")
	require.Equal(t, "Delhivery", cn.CarrierName())

	r.pack(t, t4, "Gati")
	cn = r.note(t)
	require.Equal(t, consignmentnote.StatusPending, cn.Status())
	require.Equal(t, t4, cn.PackedAt())
	require.Nil(t, cn.WithdrawnAt())
}

// Task 8 review important 2: a packed order is reopened while its note is dispatching (the withdraw skips a dispatching
// note, and records the reopen), then Orders refuses the attempt. The failure lands under the order's note lock and meets
// the recorded reopen: the note ends withdrawn, not a retryable dispatch_failed note for an order back at quotation.
func TestFailDispatch_AReopenedOrdersFailedDispatchLandsWithdrawn(t *testing.T) {
	t.Parallel()
	packedAt := fixedNow().Add(-2 * time.Hour)
	r := newReopenRig(t)
	r.pack(t, packedAt, "BlueDart")
	cn := r.note(t)
	attempt := uuid.New()
	require.NoError(t, cn.RequestDispatch(attempt.String(), "DKT-1", cn.CreatedByMembershipID(), packedAt.Add(time.Minute)))
	reopenedAt := fixedNow().Add(-time.Hour)
	r.reopen(t, reopenedAt, "packed")
	require.Equal(t, consignmentnote.StatusDispatching, r.note(t).Status(), "a dispatching note is not withdrawn by the reopen")

	r.lock.Locked = nil
	require.NoError(t, r.outcome.HandleRefused(t.Context(), refusedEvent(cn, attempt, "order_not_invoiced")))
	got := r.note(t)
	require.Equal(t, consignmentnote.StatusWithdrawn, got.Status())
	require.Equal(t, reopenedAt, *got.WithdrawnAt())
	require.Empty(t, got.DispatchFailureCode())
	require.Equal(t, []consignmentnote.OrderID{r.orderID}, r.lock.Locked, "the failure takes the order's note lock first")

	require.NoError(t, r.outcome.HandleRefused(t.Context(), refusedEvent(cn, attempt, "order_not_invoiced")), "a redelivery acks")
	require.Equal(t, consignmentnote.StatusWithdrawn, r.note(t).Status())
}

// A failed dispatch of an order never reopened stays dispatch_failed (retryable).
func TestFailDispatch_WithoutAReopenStaysDispatchFailed(t *testing.T) {
	t.Parallel()
	r := newReopenRig(t)
	r.pack(t, fixedNow().Add(-time.Hour), "BlueDart")
	cn := r.note(t)
	attempt := uuid.New()
	require.NoError(t, cn.RequestDispatch(attempt.String(), "DKT-1", cn.CreatedByMembershipID(), fixedNow()))
	require.NoError(t, r.outcome.HandleRefused(t.Context(), refusedEvent(cn, attempt, "order_not_invoiced")))
	require.Equal(t, consignmentnote.StatusDispatchFailed, r.note(t).Status())
}

// Task 8 review minor 3: a packed order is reopened and then cancelled at quotation, and the first pack's create lags
// both (each reaches a different Dispatch handler). The cancel finds no note and is recorded; the late create of the
// older pack finds it and makes the note failed for the cancelled order, not withdrawn. Either order of the reopen and
// the cancel ends the same.
func TestOrderCancelled_AReopenedOrdersLateFirstPackLandsFailed(t *testing.T) {
	t.Parallel()
	packedAt, reopenedAt := fixedNow().Add(-2*time.Hour), fixedNow().Add(-time.Hour)
	for name, first := range map[string]string{"reopen then cancel": "reopen", "cancel then reopen": "cancel"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newReopenRig(t)
			cancel := func() {
				require.NoError(t, r.cancel.Handle(t.Context(), cancelledEvent(r.tid.String(), r.orderID.String(), "quotation_approved")))
			}
			if first == "reopen" {
				r.reopen(t, reopenedAt, "packed")
				cancel()
			} else {
				cancel()
				r.reopen(t, reopenedAt, "packed")
			}
			r.pack(t, packedAt, "BlueDart") // late
			cn := r.note(t)
			require.Equal(t, consignmentnote.StatusFailed, cn.Status(), "the cancel wins over the reopen")
			require.Equal(t, "order cancelled: customer withdrew", cn.FailureReason())

			r.pack(t, packedAt, "BlueDart") // redelivered
			require.Equal(t, consignmentnote.StatusFailed, r.note(t).Status())
		})
	}
}

// dispatchingAt packs the order at packedAt and starts a dispatch attempt of its note.
func (r *reopenRig) dispatchingAt(t *testing.T, packedAt time.Time) (*consignmentnote.ConsignmentNote, uuid.UUID) {
	t.Helper()
	r.pack(t, packedAt, "BlueDart")
	cn := r.note(t)
	attempt := uuid.New()
	require.NoError(t, cn.RequestDispatch(attempt.String(), "DKT-1", cn.CreatedByMembershipID(), packedAt.Add(time.Minute)))
	return cn, attempt
}

// Task 8 re-review 2 (ruling): a newer pack that finds the note dispatching is recorded on the note (decided by a
// stored fact, as the reopen and the cancel are) and the event is acked: nothing is retried or dead-lettered.
// Dispatching (pack t0), reopen t1, repack t2: the note keeps dispatching t0 and records the t2 pack; the redelivered t2
// pack changes nothing; Orders' refusal applies the stored pack, so the note is pending at t2 with the new carrier
// (the t1 reopen is before t2, so it is not withdrawn).
func TestCreateConsignmentNote_ARepackWhileDispatchingIsAppliedWhenTheAttemptFails(t *testing.T) {
	t.Parallel()
	t0 := fixedNow().Add(-3 * time.Hour)
	t1, t2 := t0.Add(time.Hour), t0.Add(2*time.Hour)
	r := newReopenRig(t)
	cn, attempt := r.dispatchingAt(t, t0)
	r.reopen(t, t1, "packed")

	require.NoError(t, r.packAt(t, t2, "Delhivery"), "the repack is recorded and acked, never retried")
	got := r.note(t)
	require.Equal(t, consignmentnote.StatusDispatching, got.Status())
	require.Equal(t, t0, got.PackedAt(), "the running attempt's note still serves t0")
	require.NotNil(t, got.PendingRepack())
	require.Equal(t, t2, got.PendingRepack().PackedAt)
	require.Equal(t, "Delhivery", got.PendingRepack().CarrierName)

	require.NoError(t, r.packAt(t, t2, "Delhivery"), "a redelivered repack")
	require.Equal(t, t2, r.note(t).PendingRepack().PackedAt)

	require.NoError(t, r.outcome.HandleRefused(t.Context(), refusedEvent(cn, attempt, "order_not_invoiced")))
	got = r.note(t)
	require.Equal(t, consignmentnote.StatusPending, got.Status())
	require.Equal(t, t2, got.PackedAt())
	require.Equal(t, "Delhivery", got.CarrierName())
	require.Nil(t, got.PendingRepack(), "applied")
	require.Nil(t, got.WithdrawnAt())
	require.Empty(t, got.DispatchFailureCode())
}

// The attempt succeeds instead: the goods left under the attempt's docket, so the note is dispatched with it (history).
// The t2 pack stays on the note as a readable record ("packed again at t2"), never discarded silently.
func TestCreateConsignmentNote_ARepackWhileDispatchingStaysRecordedWhenTheAttemptSucceeds(t *testing.T) {
	t.Parallel()
	t0 := fixedNow().Add(-3 * time.Hour)
	t1, t2 := t0.Add(time.Hour), t0.Add(2*time.Hour)
	r := newReopenRig(t)
	cn, attempt := r.dispatchingAt(t, t0)
	r.reopen(t, t1, "packed")
	require.NoError(t, r.packAt(t, t2, "Delhivery"))

	require.NoError(t, r.outcome.HandleDispatched(t.Context(), dispatchedEvent(cn, attempt)))
	got := r.note(t)
	require.Equal(t, consignmentnote.StatusDispatched, got.Status())
	require.Equal(t, "DKT-1", got.DocketNumber())
	require.Equal(t, t0, got.PackedAt())
	require.Equal(t, "BlueDart", got.CarrierName())
	require.NotNil(t, got.PendingRepack(), "the t2 pack is kept as a record")
	require.Equal(t, t2, got.PendingRepack().PackedAt)
	require.Equal(t, "Delhivery", got.PendingRepack().CarrierName)

	require.NoError(t, r.packAt(t, t2, "Delhivery"), "a redelivered repack of a dispatched note")
	require.Equal(t, consignmentnote.StatusDispatched, r.note(t).Status())
}

// A repack while dispatching, then a later reopen at t3, then Orders' refusal: the stored t2 pack is applied, and the t3
// reopen (after t2) withdraws the note.
func TestCreateConsignmentNote_ARepackWhileDispatchingThenALaterReopenLandsWithdrawn(t *testing.T) {
	t.Parallel()
	t0 := fixedNow().Add(-4 * time.Hour)
	t1, t2, t3 := t0.Add(time.Hour), t0.Add(2*time.Hour), t0.Add(3*time.Hour)
	r := newReopenRig(t)
	cn, attempt := r.dispatchingAt(t, t0)
	r.reopen(t, t1, "packed")
	require.NoError(t, r.packAt(t, t2, "Delhivery"))
	r.reopen(t, t3, "packed")
	require.Equal(t, consignmentnote.StatusDispatching, r.note(t).Status())

	require.NoError(t, r.outcome.HandleRefused(t.Context(), refusedEvent(cn, attempt, "order_not_invoiced")))
	got := r.note(t)
	require.Equal(t, consignmentnote.StatusWithdrawn, got.Status())
	require.Equal(t, t3, *got.WithdrawnAt())
	require.Equal(t, t2, got.PackedAt(), "withdrawn, serving the stored t2 pack")
	require.Equal(t, "Delhivery", got.CarrierName())
	require.Nil(t, got.PendingRepack())
}

// Two packs after the dispatch started, delivered out of order: the t3 pack is recorded first, and the late t2 pack
// never overwrites it.
func TestCreateConsignmentNote_AnOlderPackNeverOverwritesANewerStoredOne(t *testing.T) {
	t.Parallel()
	t0 := fixedNow().Add(-4 * time.Hour)
	t2, t3 := t0.Add(2*time.Hour), t0.Add(3*time.Hour)
	r := newReopenRig(t)
	cn, attempt := r.dispatchingAt(t, t0)
	require.NoError(t, r.packAt(t, t3, "Gati"))
	require.NoError(t, r.packAt(t, t2, "Delhivery"))
	require.Equal(t, t3, r.note(t).PendingRepack().PackedAt)
	require.Equal(t, "Gati", r.note(t).PendingRepack().CarrierName)

	require.NoError(t, r.outcome.HandleRefused(t.Context(), refusedEvent(cn, attempt, "order_not_invoiced")))
	require.Equal(t, t3, r.note(t).PackedAt())
	require.Equal(t, "Gati", r.note(t).CarrierName())
}

// A repack is recorded on a dispatching note, then the order is cancelled (the note fails), then Orders' late refusal of
// the attempt arrives: the note stays failed and the stored pack stays as a record, never applied.
func TestCreateConsignmentNote_ACancelWhileAPackWaitsKeepsTheNoteFailed(t *testing.T) {
	t.Parallel()
	t0 := fixedNow().Add(-4 * time.Hour)
	t1, t2 := t0.Add(time.Hour), t0.Add(2*time.Hour)
	r := newReopenRig(t)
	cn, attempt := r.dispatchingAt(t, t0)
	r.reopen(t, t1, "packed")
	require.NoError(t, r.packAt(t, t2, "Delhivery"))
	require.NoError(t, r.cancel.Handle(t.Context(), cancelledEvent(r.tid.String(), r.orderID.String(), "packed")))
	require.Equal(t, consignmentnote.StatusFailed, r.note(t).Status())

	require.NoError(t, r.outcome.HandleRefused(t.Context(), refusedEvent(cn, attempt, "order_not_invoiced")))
	got := r.note(t)
	require.Equal(t, consignmentnote.StatusFailed, got.Status(), "a cancelled order's note is never revived")
	require.Equal(t, t0, got.PackedAt())
	require.NotNil(t, got.PendingRepack(), "the stored pack stays as a record")
	require.Equal(t, t2, got.PendingRepack().PackedAt)
}

// Review G2c B2: a consignment note created late for an order that was cancelled is a
// pending note on a cancelled order, so the ingest and cancel handlers are never replayed
// automatically. The two saga answers (dispatched, refused) are, and only they: each is
// guarded by the note's state and attempt id, so a replay settles nothing twice.
func TestHandlers_OnlyTheTwoDispatchOutcomesAreReplaySafe(t *testing.T) {
	t.Parallel()
	plain := subscribers.Handlers(&subscribers.OrderPackedIngestor{}, &subscribers.OrderCancelledSubscriber{})
	require.Empty(t, messaging.ReplaySafeHandlerNames(plain))
	require.Len(t, plain, 2)

	outcomes := subscribers.DispatchOutcomeHandlers(newOutcome(consignmentnotetest.NewFakeRepository()))
	all := append(slices.Clone(plain), outcomes...)
	require.ElementsMatch(t,
		[]string{subscribers.HandlerOrderDispatched, subscribers.HandlerOrderDispatchRefused},
		messaging.ReplaySafeHandlerNames(all))
}

// F12: the withdraw is replay-safe once it decides by the note's pack time (a late reopen keeps a newer pack's note).
func TestOrderReopenedHandlers_AreReplaySafe(t *testing.T) {
	t.Parallel()
	handlers := subscribers.OrderReopenedHandlers(&subscribers.OrderReopenedSubscriber{})
	require.Equal(t, []string{subscribers.HandlerWithdrawOnOrderReopened}, messaging.ReplaySafeHandlerNames(handlers))
	require.Equal(t, "dispatch.subscribers.WithdrawOnOrderReopened", subscribers.HandlerWithdrawOnOrderReopened)
	require.Empty(t, subscribers.OrderReopenedHandlers(nil))
}
