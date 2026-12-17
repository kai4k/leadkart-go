package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cancelsettlement"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cancelsettlement/cancelsettlementtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
)

// The order read's cancellation (Task 10): none for an order that is not cancelled; pending until the settlement runs,
// stalled once it has waited past the saga's stall time (never timed out); settled with what was kept and refunded;
// failed with why (F18), moving nothing. The money is the person's choice, none when nothing was on the order.
func TestOrderCancellation_PendingSettledOrFailed(t *testing.T) {
	t.Parallel()
	tid := tenant.ID(uuid.NewString())
	cancelledAt := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	settlements := cancelsettlementtest.NewFakeRepository()
	at := cancelledAt
	after := &fakeAftermath{byOrder: map[string]query.ReturnsAfterSettlement{}}
	h := query.NewOrderCancellationHandler(settlements, after, func() time.Time { return at })
	view := func(money string) query.OrderView {
		return query.OrderView{ID: uuid.NewString(), CancelledAt: &cancelledAt, CancelRequestedAt: cancelledAt, CancelMoney: money}
	}
	read := func(v query.OrderView) *query.CancellationView {
		t.Helper()
		res, err := h.Handle(t.Context(), query.OrderCancellationQuery{TenantID: tid, Order: v})
		require.NoError(t, err)
		return res.Cancellation
	}
	record := func(v query.OrderView, in cancelsettlement.NewInput) {
		t.Helper()
		in.TenantID, in.OrderID, in.At = tid, cancelsettlement.ID(v.ID), cancelledAt
		in.Author = creditapplication.Author{MembershipID: membership.ID(uuid.NewString())}
		s, err := cancelsettlement.New(in)
		require.NoError(t, err)
		require.NoError(t, settlements.Add(t.Context(), s))
	}

	require.Nil(t, read(query.OrderView{ID: uuid.NewString()}), "not cancelled")

	pending := view("refund")
	require.Equal(t, &query.CancellationView{Money: "refund", Settlement: query.SettlementPending}, read(pending))
	at = cancelledAt.Add(messaging.SagaStallAfter + time.Second)
	require.Equal(t, &query.CancellationView{Money: "refund", Settlement: query.SettlementPending, Stalled: true}, read(pending))
	retried := view("refund")
	retried.CancelRequestedAt = at // a Try again restarts the clock: the stall counts from the request, not the cancel
	require.Equal(t, &query.CancellationView{Money: "refund", Settlement: query.SettlementPending}, read(retried))

	kept := view("keep_as_advance")
	record(kept, cancelsettlement.NewInput{Money: cancelsettlement.MoneyKeep, KeptPaise: 30_000})
	require.Equal(t, &query.CancellationView{Money: "keep_as_advance", Settlement: query.SettlementSettled, KeptPaise: 30_000}, read(kept))

	failed := view("refund")
	record(failed, cancelsettlement.NewInput{Money: cancelsettlement.MoneyRefund, Outcome: cancelsettlement.Failed,
		FailureReason: cancelsettlement.ReasonRefundDatedBeforeMoney})
	require.Equal(t, &query.CancellationView{Money: "refund", Settlement: query.SettlementFailed, FailureReason: "refund_dated_before_money"},
		read(failed))

	none := view("")
	record(none, cancelsettlement.NewInput{Money: cancelsettlement.MoneyNone})
	require.Equal(t, &query.CancellationView{Money: "none", Settlement: query.SettlementSettled}, read(none))

	// a cleared cheque that bounced after the settlement (owner ruling): its return is shown, and, kept as an advance by a
	// transfer, the transfer's receipt is named so the person can cancel the advance the return left unfunded; a refund
	// names no receipt; a failed settlement shows the return too
	keptThenBounced := view("keep_as_advance")
	record(keptThenBounced, cancelsettlement.NewInput{Money: cancelsettlement.MoneyKeep, KeptPaise: 5_000})
	transfer := uuid.NewString()
	after.byOrder[keptThenBounced.ID] = query.ReturnsAfterSettlement{ReturnedPaise: 5_000, TransferReceiptID: transfer}
	require.Equal(t, &query.CancellationView{Money: "keep_as_advance", Settlement: query.SettlementSettled, KeptPaise: 5_000,
		ReturnedAfterSettlementPaise: 5_000, TransferReceiptID: transfer}, read(keptThenBounced))
	require.Equal(t, cancelledAt, after.settledAt[keptThenBounced.ID], "read against the settlement's moment")

	refundedThenBounced := view("refund")
	record(refundedThenBounced, cancelsettlement.NewInput{Money: cancelsettlement.MoneyRefund, RefundedPaise: 5_000})
	after.byOrder[refundedThenBounced.ID] = query.ReturnsAfterSettlement{ReturnedPaise: 5_000, TransferReceiptID: uuid.NewString()}
	require.Equal(t, &query.CancellationView{Money: "refund", Settlement: query.SettlementSettled, RefundedPaise: 5_000,
		ReturnedAfterSettlementPaise: 5_000}, read(refundedThenBounced), "a refund kept no advance to undo")

	reads := len(after.settledAt)
	read(pending)
	require.Len(t, after.settledAt, reads, "no settlement, nothing to read after it")
}

// fakeAftermath answers the returns recorded after an order's settlement, as given, and keeps the moment it was asked
// against.
type fakeAftermath struct {
	byOrder   map[string]query.ReturnsAfterSettlement
	settledAt map[string]time.Time
}

func (f *fakeAftermath) GetReturnsAfterSettlement(_ context.Context, _ tenant.ID, orderID string, settledAt time.Time) (query.ReturnsAfterSettlement, error) {
	if f.settledAt == nil {
		f.settledAt = map[string]time.Time{}
	}
	f.settledAt[orderID] = settledAt
	return f.byOrder[orderID], nil
}
