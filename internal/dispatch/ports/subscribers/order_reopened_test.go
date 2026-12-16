package subscribers_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote/consignmentnotetest"
	"github.com/leadkart/leadkart-go/internal/dispatch/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// reopenRig is one order's note path: the pack's ingestor and the reopen's subscriber over the same fakes.
type reopenRig struct {
	notes    *consignmentnotetest.FakeRepository
	packed   *subscribers.OrderPackedIngestor
	reopened *subscribers.OrderReopenedSubscriber
	tid      tenant.ID
	orderID  consignmentnote.OrderID
}

func newReopenRig(t *testing.T) *reopenRig {
	t.Helper()
	notes, reopens, lock := consignmentnotetest.NewFakeRepository(), consignmentnotetest.NewFakeReopenRepository(), &consignmentnotetest.FakeOrderNotesLocker{}
	return &reopenRig{
		notes: notes, tid: tenant.ID(ids.NewV7().String()), orderID: consignmentnote.OrderID(ids.NewV7().String()),
		packed: subscribers.NewOrderPackedIngestor(command.NewCreateConsignmentNoteHandler(fakeUoW{}, notes, lock, reopens, fixedNow,
			func() consignmentnote.ID { return consignmentnote.ID(ids.NewV7().String()) })),
		reopened: subscribers.NewOrderReopenedSubscriber(command.NewWithdrawForReopenHandler(fakeUoW{}, notes, lock, reopens)),
	}
}

func (r *reopenRig) pack(t *testing.T, at time.Time, carrier string) {
	t.Helper()
	evt := validEvent(r.tid.String(), r.orderID.String())
	evt.PackedAtUTC, evt.CarrierName = at, carrier
	require.NoError(t, r.packed.Handle(t.Context(), &evt))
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
	h, _ := buildCancelHandlerOn(t, r.notes)
	require.NoError(t, h.Handle(t.Context(), cancelledEvent(r.tid.String(), r.orderID.String(), "quotation_approved")))
	require.Equal(t, consignmentnote.StatusFailed, r.note(t).Status())
}
