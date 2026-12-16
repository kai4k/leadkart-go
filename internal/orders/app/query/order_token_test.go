package query_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque/chequetest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment/paymenttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt/receipttest"
)

// tokenReads is one order and the rows its token is read from, over fakes.
type tokenReads struct {
	tid      tenant.ID
	lead     string
	by       membership.ID
	at       time.Time
	orders   *ordertest.FakeRepository
	receipts *receipttest.FakeRepository
	payments *paymenttest.FakeRepository
	cheques  *chequetest.FakeRepository
	order    *order.Order
	clock    time.Time
}

func newTokenReads(t *testing.T) *tokenReads {
	t.Helper()
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	r := &tokenReads{tid: tenant.ID(uuid.NewString()), lead: uuid.NewString(), by: membership.ID(uuid.NewString()), at: at, clock: at,
		orders: ordertest.NewFakeRepository(), receipts: receipttest.NewFakeRepository(), payments: paymenttest.NewFakeRepository(),
		cheques: chequetest.NewFakeRepository()}
	o, err := order.New(order.NewInput{NumberSeq: 1, ID: order.ID(uuid.NewString()), TenantID: r.tid, ApprovedQuotationID: quotation.ID(uuid.NewString()),
		CustomerLeadID: quotation.CustomerLeadID(r.lead), ConfirmedItems: []quotation.LineItem{{ProductID: uuid.NewString(), SKU: "S", Quantity: 1,
			UnitMrpPaise: 100_000, UnitSalePaise: 100_000, HSN: "30049099"}},
		CreatedByMembershipID: r.by, Now: at, TaxRule: gsttax.Sales{}, TaxBasis: quotationtest.Within})
	require.NoError(t, err)
	require.NoError(t, r.orders.Add(t.Context(), o))
	r.order = o
	return r
}

func (r *tokenReads) read(t *testing.T) *query.OrderTokenView {
	t.Helper()
	v, err := query.NewOrderTokenHandler(r.orders, r.receipts, r.payments, r.cheques, func() time.Time { return r.clock }).
		Handle(t.Context(), query.OrderTokenQuery{TenantID: r.tid, OrderID: r.order.ID()})
	require.NoError(t, err)
	return v
}

// tokenReceipt stores a receipt of 30,000 earmarked to the order (pending) and returns it.
func (r *tokenReads) tokenReceipt(t *testing.T) *receipt.Receipt {
	t.Helper()
	rc, err := receipt.New(receipt.NewInput{ID: receipt.ID(uuid.NewString()), TenantID: r.tid, NumberSeq: 7, CustomerLeadID: r.lead, AmountPaise: 30_000,
		Method: payment.MethodUPI, ReceivedOn: r.at, OrderID: r.order.ID().String(), By: r.by, Now: r.at})
	require.NoError(t, err)
	require.NoError(t, r.receipts.Add(t.Context(), rc))
	return rc
}

// A receipt waiting for the order's answer is the order's token, pending, and stalls after the saga's stall time; once
// the order holds it and is invoiced it is applying; once applied, it is neither.
func TestOrderToken_AReceiptFromPendingToApplied(t *testing.T) {
	t.Parallel()
	r := newTokenReads(t)
	require.Nil(t, r.read(t), "no token yet")

	rc := r.tokenReceipt(t)
	want := query.OrderTokenView{Kind: "receipt", ReceiptID: rc.ID().String(), Number: "RCT-0007", AmountPaise: 30_000, Earmark: "pending"}
	require.Equal(t, want, *r.read(t))
	r.clock = r.at.Add(messaging.SagaStallAfter)
	want.Stalled = true
	require.Equal(t, want, *r.read(t), "a pending token is visible and stalls, never times out")

	require.True(t, rc.HoldEarmark(r.at))
	require.NoError(t, r.order.RecordToken(order.TokenRef{Kind: order.TokenReceipt, ID: rc.ID().String()}, r.by, r.at))
	r.clock = r.at
	want.Earmark, want.Stalled = "held", false
	require.Equal(t, want, *r.read(t), "held before the invoice: not applying")

	require.NoError(t, r.order.Confirm(r.by, r.at))
	require.NoError(t, r.order.MarkPacked(r.by, r.at))
	require.NoError(t, r.order.AttachInvoice(uuid.NewString(), r.by, r.at))
	want.Applying = true
	require.Equal(t, want, *r.read(t))

	_, moved := rc.ApplyEarmark(100_000, r.at)
	require.True(t, moved)
	want.Earmark, want.Applying = "applied", false
	require.Equal(t, want, *r.read(t))
}

// A cleared cheque line paying the token is read from the payment rows: its cheque's number and amount, and 0 once the
// bank took the line back (the order's ref still names it when the order has moved on).
func TestOrderToken_AChequeLineIsReadFromThePayments(t *testing.T) {
	t.Parallel()
	r := newTokenReads(t)
	c, err := cheque.New(cheque.NewInput{ID: cheque.ID(uuid.NewString()), TenantID: r.tid, CustomerLeadID: r.lead, Number: "004701",
		DraweeBank: "HDFC Bank", DrawerName: "Sharma Medicos", AmountPaise: 25_000, ChequeDate: r.at, ReceivedOn: r.at, CreatedBy: r.by, Now: r.at,
		Allocations: []cheque.Allocation{{OrderID: r.order.ID().String(), AmountPaise: 25_000, By: r.by}}})
	require.NoError(t, err)
	require.NoError(t, r.cheques.Add(t.Context(), c))
	line := func(kind payment.Kind) *payment.Payment {
		p, err := payment.New(payment.NewInput{ID: payment.ID(uuid.NewString()), TenantID: r.tid, OrderID: r.order.ID(), Kind: kind,
			Method: payment.MethodCheque, AmountPaise: 25_000, ReceivedAt: r.at, RecordedAt: r.at, RecordedByMembership: r.by,
			ChequeID: c.ID().String(), ChequePresentation: 1})
		require.NoError(t, err)
		require.NoError(t, r.payments.Add(t.Context(), p))
		return p
	}
	paid := line(payment.KindFull)
	require.NoError(t, r.order.RecordToken(order.TokenRef{Kind: order.TokenChequePayment, ID: paid.ID().String()}, r.by, r.at))
	want := query.OrderTokenView{Kind: "cheque_payment", PaymentID: paid.ID().String(), Number: "004701", AmountPaise: 25_000}
	require.Equal(t, want, *r.read(t))

	require.NoError(t, r.order.Confirm(r.by, r.at))
	line(payment.KindChequeReturn)
	want.AmountPaise = 0
	require.Equal(t, want, *r.read(t), "the ref is not live money")
}
