package subscribers_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipteffect"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipteffect/receipteffecttest"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
	"github.com/leadkart/leadkart-go/internal/orders/ports/subscribers"
)

// noMoney is an order with nothing besides the cancelled receipt and no cheque in hand.
type noMoney struct{ orders *ordertest.FakeRepository }

func (m noMoney) GetOrderMoneyFacts(ctx context.Context, tid tenant.ID, orderID, _ string) (order.MoneyFacts, error) {
	o, err := m.orders.GetByID(ctx, tid, order.ID(orderID))
	if err != nil {
		return order.MoneyFacts{}, err
	}
	return order.MoneyFacts{State: o.State()}, nil
}

func (noMoney) ListChequesInHandForOrder(context.Context, tenant.ID, string) ([]order.ChequeRef, error) {
	return nil, nil
}

func (noMoney) PaymentReferenceTaken(context.Context, tenant.ID, string) (bool, error) {
	return false, nil
}

func (noMoney) ChequeReturnedSincePaise(context.Context, tenant.ID, string, time.Time) (int64, error) {
	return 0, nil
}

// The order's step of a receipt cancel runs on orders.receipt_cancelled.v1 with an order: the event's by_membership_id
// moves the order (an operator's session membership), its author pair's person is named on the order's cancel, and its
// money fields reach the cancel. A receipt of no order is not the step's. An event of an order that is not there, or
// without an actor, can never succeed: dead-lettered, not retried.
func TestReceiptCancelledSubscriber_RunsTheOrdersStep(t *testing.T) {
	t.Parallel()
	tid, session, person, lead := uuid.New(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	orders, effects := ordertest.NewFakeRepository(), receipteffecttest.NewFakeRepository()
	// tokenPaid stores a token_paid order whose token is a new receipt, and returns both.
	tokenPaid := func() (*order.Order, string) {
		o, err := order.New(order.NewInput{NumberSeq: 1, ID: order.ID(uuid.NewString()), TenantID: tenant.ID(tid.String()),
			ApprovedQuotationID: quotation.ID(uuid.NewString()), CustomerLeadID: quotation.CustomerLeadID(lead),
			ConfirmedItems:        []quotation.LineItem{{ProductID: uuid.NewString(), SKU: "S", Quantity: 1, UnitMrpPaise: 100, UnitSalePaise: 100}},
			CreatedByMembershipID: membership.ID(session), Now: now(), TaxRule: gsttax.Sales{}, TaxBasis: quotationtest.Within})
		require.NoError(t, err)
		receiptID := uuid.NewString()
		require.NoError(t, o.RecordToken(order.TokenRef{Kind: order.TokenReceipt, ID: receiptID}, membership.ID(session), now()))
		require.NoError(t, orders.Add(t.Context(), o))
		return o, receiptID
	}
	o, receiptID := tokenPaid()
	s := subscribers.NewReceiptCancelledSubscriber(command.NewApplyReceiptCancelHandler(fakeUoW{}, orders, effects, &fakeMoneyLock{},
		noMoney{orders: orders}, now, uuid.NewString))
	on := time.Date(2026, 6, 4, 0, 0, 0, 0, time.UTC)
	evt := &integrationevents.ReceiptCancelledV1{TenantIDClaim: tid, ReceiptID: receiptID, CustomerLeadID: lead, OrderID: o.ID().String(),
		OrderChoice: "cancel_order", OrderStateSeen: "token_paid", Money: "refund", Refund: &integrationevents.RefundInstruction{Method: "neft", Reference: "UTR-9", RefundedOn: on},
		Reason: "entered twice", ByMembershipID: session, CancelledByOperatorPersonID: person, OccurredAtUTC: now()}

	plain := *evt
	plain.OrderID, plain.OrderChoice, plain.Money, plain.Refund = "", "", "", nil
	require.NoError(t, s.Handle(t.Context(), &plain))
	require.Zero(t, effects.Len(), "a receipt of no order is not the step's")

	require.NoError(t, s.Handle(t.Context(), evt))
	got, err := orders.GetByID(t.Context(), tenant.ID(tid.String()), o.ID())
	require.NoError(t, err)
	require.Equal(t, order.StateCancelled, got.State())
	require.Equal(t, order.MoneyRefund, got.CancelMoney())
	var ce order.CancelledEvent
	for _, e := range orders.DrainedEvents {
		if c, ok := e.(order.CancelledEvent); ok {
			ce = c
		}
	}
	require.Equal(t, membership.ID(session), ce.CancelledByMembership)
	require.Equal(t, person, ce.CancelledByOperatorPersonID)
	require.Equal(t, &order.RefundInstruction{Method: "neft", Reference: "UTR-9", RefundedOn: on}, ce.Refund)
	e, err := effects.GetByID(t.Context(), tenant.ID(tid.String()), receipteffect.ID(receiptID))
	require.NoError(t, err)
	require.Equal(t, receipteffect.Applied, e.Status())

	// at least once: the same event again (a retry re-publishes it) settles nothing twice, the order is cancelled once
	require.NoError(t, s.Handle(t.Context(), evt))
	cancels := 0
	for _, d := range orders.DrainedEvents {
		if c, ok := d.(order.CancelledEvent); ok && c.OrderID == o.ID() {
			cancels++
		}
	}
	require.Equal(t, 1, cancels, "a redelivery cancels the order once")
	require.Equal(t, 1, effects.Len(), "and records its outcome once")

	// order_state_seen reaches the step: a choice made on a confirmed order arriving on a token_paid one moved on
	other, otherReceipt := tokenPaid()
	seenElsewhere := *evt
	seenElsewhere.ReceiptID, seenElsewhere.OrderID, seenElsewhere.OrderStateSeen = otherReceipt, other.ID().String(), "confirmed"
	require.NoError(t, s.Handle(t.Context(), &seenElsewhere))
	e, err = effects.GetByID(t.Context(), tenant.ID(tid.String()), receipteffect.ID(otherReceipt))
	require.NoError(t, err)
	require.Equal(t, receipteffect.Failed, e.Status())
	require.Equal(t, receipteffect.ReasonOrderMovedOn, e.Reason())
	got, err = orders.GetByID(t.Context(), tenant.ID(tid.String()), other.ID())
	require.NoError(t, err)
	require.Equal(t, order.StateQuotationApproved, got.State(), "only the cancelled token comes off")

	missing := *evt
	missing.OrderID = uuid.NewString()
	require.True(t, messaging.IsNonRetryable(s.Handle(t.Context(), &missing)), "an order that is not there")
	noActor := *evt
	noActor.ByMembershipID = ""
	require.True(t, messaging.IsNonRetryable(s.Handle(t.Context(), &noActor)), "no actor")
}
