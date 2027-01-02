package command_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
)

func (r *chequeRig) undoClearance(t *testing.T, id cheque.ID) {
	t.Helper()
	h := command.NewUndoChequeClearanceHandler(fakeUoW{}, &fakeMoneyLock{}, r.cheques, r.payments, r.events, r.clock(),
		func() payment.ID { return payment.ID(uuid.NewString()) })
	require.NoError(t, h.Handle(t.Context(), command.UndoChequeCommand{TenantID: r.tid, ChequeID: id, Reason: "cleared the wrong cheque", By: r.actor}))
}

// Undoing a wrong clear adds one cheque_return per cleared line, naming it, and leaves the cheque at the bank; it can be
// cleared again and that money counts.
func TestUndoChequeClearance_TakesTheMoneyBackWithSecondRows(t *testing.T) {
	t.Parallel()
	r := newChequeRig(t)
	id := r.clearedCheque(t, "004701", 25000)
	r.take(t, r.paidEvents()[0])

	r.undoClearance(t, id)

	c, _ := r.cheques.GetByID(t.Context(), r.tid, id)
	require.Equal(t, cheque.StateDeposited, c.State())
	paid, _ := r.payments.ListByOrder(t.Context(), r.tid, r.orderID)
	require.Len(t, paid, 2)
	require.Len(t, r.returnedEvents(), 1)
	r.giveBack(t, r.returnedEvents()[0])
	require.Equal(t, order.StateQuotationApproved, r.orderState(t))
	r.take(t, r.paidEvents()[0]) // a late redelivery of the undone line
	require.Equal(t, order.StateQuotationApproved, r.orderState(t))

	require.NoError(t, r.clear.Handle(t.Context(), command.ClearChequeCommand{TenantID: r.tid, ChequeID: id, By: r.actor}))
	r.take(t, r.paidEvents()[1])
	require.Equal(t, order.StateTokenPaid, r.orderState(t), "the second clearance of the same presentation counts")

	// a bounce after it takes back the second payment, not the undone one
	require.NoError(t, r.bounce.Handle(t.Context(), command.BounceChequeCommand{TenantID: r.tid, ChequeID: id, Reason: cheque.ReasonInsufficientFunds, By: r.actor}))
	require.Equal(t, r.paidEvents()[1].PaymentID, r.returnedEvents()[1].PaymentID)
}

// The token moves to a line that was cleared again after an undo.
func TestReturnChequeToken_MovesToAReclearedLine(t *testing.T) {
	t.Parallel()
	r := newChequeRig(t)
	first := r.clearedCheque(t, "004702", 25000)
	r.take(t, r.paidEvents()[0])
	other := r.clearedCheque(t, "004703", 10000)
	r.undoClearance(t, other)
	require.NoError(t, r.clear.Handle(t.Context(), command.ClearChequeCommand{TenantID: r.tid, ChequeID: other, By: r.actor}))

	r.undoClearance(t, first)
	returned := r.returnedEvents()
	r.giveBack(t, returned[len(returned)-1])
	require.Equal(t, order.StateTokenPaid, r.orderState(t))
}
