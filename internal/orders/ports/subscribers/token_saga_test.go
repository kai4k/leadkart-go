package subscribers_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication/creditapplicationtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice/invoicetest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt/receipttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/tokenanswer/tokenanswertest"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
	"github.com/leadkart/leadkart-go/internal/orders/ports/subscribers"
)

// sagaEvents records what the order's transactions enqueue.
type sagaEvents struct{ events []integrationevents.Event }

func (s *sagaEvents) EnqueueInTx(_ context.Context, evs ...integrationevents.Event) error {
	s.events = append(s.events, evs...)
	return nil
}

// The subscriber carries the token between the money and the order: a receipt recorded for an order reaches the order
// (accepted), the acceptance holds it, a refusal releases it. A plain receipt is not the saga's. A malformed event (an
// unknown receipt, a receipt of another order, an unknown reason) can never succeed: dead-lettered, not retried.
func TestTokenSagaSubscriber_CarriesTheTokenBetweenTheMoneyAndTheOrder(t *testing.T) {
	t.Parallel()
	tid, actor, lead := uuid.New(), membership.ID(uuid.NewString()), uuid.NewString()
	orders, receipts, events := ordertest.NewFakeRepository(), receipttest.NewFakeRepository(), &sagaEvents{}
	o, err := order.New(order.NewInput{NumberSeq: 1, ID: order.ID(uuid.NewString()), TenantID: tenant.ID(tid.String()),
		ApprovedQuotationID: quotation.ID(uuid.NewString()), CustomerLeadID: quotation.CustomerLeadID(lead),
		ConfirmedItems:        []quotation.LineItem{{ProductID: uuid.NewString(), SKU: "S", Quantity: 1, UnitMrpPaise: 100, UnitSalePaise: 100}},
		CreatedByMembershipID: actor, Now: now(), TaxRule: gsttax.Sales{}, TaxBasis: quotationtest.Within})
	require.NoError(t, err)
	require.NoError(t, orders.Add(t.Context(), o))
	token := func(orderID string) *receipt.Receipt {
		r, err := receipt.New(receipt.NewInput{ID: receipt.ID(uuid.NewString()), TenantID: tenant.ID(tid.String()), NumberSeq: 1, CustomerLeadID: lead,
			AmountPaise: 50, Method: payment.MethodUPI, ReceivedOn: now(), OrderID: orderID, By: actor, Now: now()})
		require.NoError(t, err)
		require.NoError(t, receipts.Add(t.Context(), r))
		return r
	}
	tokens := command.TokenMoney{Receipts: receipts, Applications: creditapplicationtest.NewFakeRepository(), Balances: creditapplicationtest.NewFakeBalances(),
		Invoices: invoicetest.NewFakeRepository(), Terms: fakeTerms{}, Now: now, NewApplicationID: func() creditapplication.ID { return creditapplication.ID(uuid.NewString()) }}
	s := subscribers.NewTokenSagaSubscriber(
		command.NewAcceptTokenReceiptHandler(fakeUoW{}, orders, receipts, tokenanswertest.NewFakeRepository(), events, now),
		command.NewHoldEarmarkHandler(fakeUoW{}, &fakeMoneyLock{}, tokens),
		command.NewReleaseEarmarkHandler(fakeUoW{}, &fakeMoneyLock{}, orders, receipts, now))
	recorded := func(r *receipt.Receipt) *integrationevents.ReceiptRecordedV2 {
		return &integrationevents.ReceiptRecordedV2{TenantIDClaim: tid, ReceiptID: r.ID().String(), CustomerLeadID: lead, AmountPaise: 50,
			OnAccountPaise: 50, OrderID: r.OrderID(), ByMembershipID: actor.String(), RecordedByMembershipID: actor.String(), OccurredAtUTC: now()}
	}

	plain := token("")
	require.NoError(t, s.HandleReceiptRecorded(t.Context(), recorded(plain)))
	require.Empty(t, events.events, "a receipt for no order is not the saga's")

	first := token(o.ID().String())
	require.NoError(t, s.HandleReceiptRecorded(t.Context(), recorded(first)))
	require.Len(t, events.events, 1)
	accepted, ok := events.events[0].(integrationevents.OrderTokenAcceptedV1)
	require.True(t, ok)
	require.NoError(t, s.HandleAccepted(t.Context(), &accepted))
	got, _ := receipts.GetByID(t.Context(), tenant.ID(tid.String()), first.ID())
	require.Equal(t, receipt.EarmarkHeld, got.Earmark())

	second := token(o.ID().String())
	require.NoError(t, s.HandleReceiptRecorded(t.Context(), recorded(second)))
	require.Len(t, events.events, 2)
	refused, ok := events.events[1].(integrationevents.OrderTokenRefusedV1)
	require.True(t, ok)
	require.Equal(t, string(receipt.ReleaseTokenAlreadyRecorded), refused.Reason)
	require.NoError(t, s.HandleRefused(t.Context(), &refused))
	got, _ = receipts.GetByID(t.Context(), tenant.ID(tid.String()), second.ID())
	require.Equal(t, receipt.EarmarkReleased, got.Earmark())

	unknown := recorded(first)
	unknown.ReceiptID = uuid.NewString()
	require.True(t, messaging.IsNonRetryable(s.HandleReceiptRecorded(t.Context(), unknown)), "a receipt that is not there")
	otherOrder := accepted
	otherOrder.OrderID = uuid.NewString()
	require.True(t, messaging.IsNonRetryable(s.HandleAccepted(t.Context(), &otherOrder)), "a receipt of another order")
	badReason := refused
	badReason.Reason = "changed_mind"
	require.True(t, messaging.IsNonRetryable(s.HandleRefused(t.Context(), &badReason)), "an unknown reason")
}

// Task 3 review M1: an order packed by LeadKart's operator person inside the company's operator scope is auto-invoiced
// by that person (the issuer pair), not by the session's synthetic membership, so the invoice and the token's
// application name the real author.
func TestAutoInvoice_AnOperatorsPackIsIssuedByTheOperatorPerson(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	operator := uuid.NewString()
	require.NoError(t, f.autoInvoice.Handle(t.Context(), &integrationevents.OrderPackedV1{
		OrderID: f.orderID.String(), TenantIDClaim: uuid.MustParse(f.tenantID.String()),
		BoxCount: 2, WeightGrams: 1500, CarrierName: "BlueDart",
		PackedAtUTC: now(), PackedByMembershipID: f.actor.String(), PackedByOperatorPersonID: operator,
	}))
	inv, err := f.invoices.GetByOrderID(t.Context(), f.tenantID, f.orderID)
	require.NoError(t, err)
	require.Equal(t, invoice.Issuer{OperatorPersonID: operator}, inv.Issuer())
}
