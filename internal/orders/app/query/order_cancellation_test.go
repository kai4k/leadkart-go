package query_test

import (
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
	h := query.NewOrderCancellationHandler(settlements, func() time.Time { return at })
	view := func(money string) query.OrderView {
		return query.OrderView{ID: uuid.NewString(), CancelledAt: &cancelledAt, CancelMoney: money}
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
}
