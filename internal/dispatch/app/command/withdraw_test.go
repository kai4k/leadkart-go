package command_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote/consignmentnotetest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
)

// the order's pack t0, its reopen t1, its repack t2
var (
	packT0   = fixedNow().Add(-3 * time.Hour)
	reopenT1 = packT0.Add(time.Hour)
	repackT2 = reopenT1.Add(time.Hour)
)

// noteRig is one order's note, its create (the pack) and its withdraw (the reopen) over the same fakes.
type noteRig struct {
	notes    *consignmentnotetest.FakeRepository
	reopens  *consignmentnotetest.FakeReopenRepository
	lock     *consignmentnotetest.FakeOrderNotesLocker
	create   command.CreateConsignmentNoteHandler
	withdraw command.WithdrawForReopenHandler
	cmd      command.CreateConsignmentNoteCommand
}

func newNoteRig(t *testing.T) *noteRig {
	t.Helper()
	r := &noteRig{notes: consignmentnotetest.NewFakeRepository(), reopens: consignmentnotetest.NewFakeReopenRepository(),
		lock: &consignmentnotetest.FakeOrderNotesLocker{}, cmd: sampleCreateCmd()}
	r.create = command.NewCreateConsignmentNoteHandler(fakeUoW{}, r.notes, r.lock, r.reopens, consignmentnotetest.NewFakeCancellationRepository(), fixedNow,
		func() consignmentnote.ID { return consignmentnote.ID(ids.NewV7().String()) })
	r.withdraw = command.NewWithdrawForReopenHandler(fakeUoW{}, r.notes, r.lock, r.reopens)
	return r
}

// pack is the order_packed of the order at at, by carrier.
func (r *noteRig) pack(t *testing.T, at time.Time, carrier string) command.CreateConsignmentNoteResult {
	t.Helper()
	cmd := r.cmd
	cmd.PackedAt, cmd.RulesJudgedAt, cmd.CarrierName = at, at, carrier
	out, err := r.create.Handle(t.Context(), cmd)
	require.NoError(t, err)
	return out
}

func (r *noteRig) reopen(t *testing.T, at time.Time) bool {
	t.Helper()
	withdrew, err := r.withdraw.Handle(t.Context(), command.WithdrawForReopenCommand{TenantID: r.cmd.TenantID, OrderID: r.cmd.OrderID, ReopenedAt: at,
		By: r.cmd.CreatedByMembershipID})
	require.NoError(t, err)
	return withdrew
}

func (r *noteRig) note(t *testing.T) *consignmentnote.ConsignmentNote {
	t.Helper()
	cn, err := r.notes.GetByOrderID(t.Context(), r.cmd.TenantID, r.cmd.OrderID)
	require.NoError(t, err)
	return cn
}

// Apply credit plan 2 T8 (F7): the order's next pack, newer than the note's, refreshes a withdrawn note to pending with
// its own carrier, boxes, weight and pack time; the same pack redelivered changes nothing. One note per order.
func TestCreateConsignmentNote_RepackReopensAWithdrawnNote(t *testing.T) {
	t.Parallel()
	r := newNoteRig(t)
	first := r.pack(t, packT0, "BlueDart")
	require.True(t, r.reopen(t, reopenT1))
	require.Equal(t, consignmentnote.StatusWithdrawn, r.note(t).Status())

	again := r.pack(t, repackT2, "Delhivery")
	require.True(t, again.Repacked)
	require.True(t, again.AlreadyExisted)
	require.Equal(t, first.ConsignmentNoteID, again.ConsignmentNoteID, "one note per order")
	cn := r.note(t)
	require.Equal(t, consignmentnote.StatusPending, cn.Status())
	require.Equal(t, "Delhivery", cn.CarrierName())
	require.Equal(t, repackT2, cn.PackedAt())
	require.Nil(t, cn.WithdrawnAt())

	redelivered := r.pack(t, repackT2, "Delhivery")
	require.False(t, redelivered.Repacked, "a redelivered pack")
	require.True(t, redelivered.AlreadyExisted)
	require.Equal(t, repackT2, r.note(t).PackedAt())
	require.Len(t, r.notes.ByOrderID, 1)
}

// F7: a reopen that reaches Dispatch before the first pack's create (no note yet) is recorded; the late create of that
// older pack makes the note withdrawn, never a pending note for an order back at quotation.
func TestCreateConsignmentNote_PackOlderThanTheReopenStaysWithdrawn(t *testing.T) {
	t.Parallel()
	r := newNoteRig(t)
	require.False(t, r.reopen(t, reopenT1), "no note to withdraw yet")
	r.pack(t, packT0, "BlueDart")
	cn := r.note(t)
	require.Equal(t, consignmentnote.StatusWithdrawn, cn.Status())
	require.Equal(t, reopenT1, *cn.WithdrawnAt())
	require.Equal(t, packT0, cn.PackedAt())

	// the repack after the reopen makes it pending
	require.True(t, r.pack(t, repackT2, "Delhivery").Repacked)
	require.Equal(t, consignmentnote.StatusPending, r.note(t).Status())
}

// A pack after the recorded reopen creates the note pending; both writers take the order's note lock first.
func TestCreateConsignmentNote_PackAfterTheReopenIsPending(t *testing.T) {
	t.Parallel()
	r := newNoteRig(t)
	r.reopen(t, reopenT1)
	r.pack(t, repackT2, "Delhivery")
	require.Equal(t, consignmentnote.StatusPending, r.note(t).Status())
	require.Equal(t, []consignmentnote.OrderID{r.cmd.OrderID, r.cmd.OrderID}, r.lock.Locked, "the withdraw and the create each take the order's note lock first")
}

// The HTTP create has no pack moment: the note serves a pack of now, and a second create answers the note as it is.
func TestCreateConsignmentNote_TheRouteNeverRepacks(t *testing.T) {
	t.Parallel()
	r := newNoteRig(t)
	cmd := r.cmd
	_, err := r.create.Handle(t.Context(), cmd)
	require.NoError(t, err)
	require.Equal(t, fixedNow(), r.note(t).PackedAt())
	cmd.CarrierName = "Delhivery"
	out, err := r.create.Handle(t.Context(), cmd)
	require.NoError(t, err)
	require.True(t, out.AlreadyExisted)
	require.False(t, out.Repacked)
	require.Equal(t, "BlueDart", r.note(t).CarrierName())
}

// A withdrawn note is never dispatched: the request is refused as for a failed note.
func TestRequestDispatch_RefusesAWithdrawnNote(t *testing.T) {
	t.Parallel()
	r := newNoteRig(t)
	r.pack(t, packT0, "BlueDart")
	require.True(t, r.reopen(t, reopenT1))
	cn := r.note(t)
	err := newRequestHandler(r.notes, &fakeAddress{facts: addressed}, fixedNow).Handle(t.Context(),
		requestCmd(r.cmd.TenantID, cn.ID(), membership.ID(ids.NewV7().String())))
	require.ErrorIs(t, err, consignmentnote.ErrInvalidTransition)
	requireStatus(t, r.notes, r.cmd.TenantID, cn.ID(), consignmentnote.StatusWithdrawn)
	require.Empty(t, requestedEvents(r.notes))
}
