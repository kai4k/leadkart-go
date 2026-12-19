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
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication/creditapplicationtest"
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
	tid       tenant.ID
	lead      string
	by        membership.ID
	at        time.Time
	receipts  *receipttest.FakeRepository
	payments  *paymenttest.FakeRepository
	cheques   *chequetest.FakeRepository
	apps      *creditapplicationtest.FakeRepository
	order     *order.Order
	clock     time.Time
	seq       int64
	earmarked []query.HeldReceiptView
}

func newTokenReads(t *testing.T) *tokenReads {
	t.Helper()
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	r := &tokenReads{tid: tenant.ID(uuid.NewString()), lead: uuid.NewString(), by: membership.ID(uuid.NewString()), at: at, clock: at,
		receipts: receipttest.NewFakeRepository(), payments: paymenttest.NewFakeRepository(), cheques: chequetest.NewFakeRepository(),
		apps: creditapplicationtest.NewFakeRepository(), seq: 6}
	o, err := order.New(order.NewInput{NumberSeq: 1, ID: order.ID(uuid.NewString()), TenantID: r.tid, ApprovedQuotationID: quotation.ID(uuid.NewString()),
		CustomerLeadID: quotation.CustomerLeadID(r.lead), ConfirmedItems: []quotation.LineItem{{ProductID: uuid.NewString(), SKU: "S", Quantity: 1,
			UnitMrpPaise: 100_000, UnitSalePaise: 100_000, HSN: "30049099"}},
		CreatedByMembershipID: r.by, Now: at, TaxRule: gsttax.Sales{}, TaxBasis: quotationtest.Within})
	require.NoError(t, err)
	r.order = o
	return r
}

// read is the order read's token, from the order as the order read loaded it (Task 7 review Minor 3: no second load).
func (r *tokenReads) read(t *testing.T) query.OrderTokenResult {
	t.Helper()
	got, err := query.NewOrderTokenHandler(r.receipts, r.payments, r.cheques, r.apps, func() time.Time { return r.clock }).
		Handle(t.Context(), query.OrderTokenQuery{TenantID: r.tid, Order: query.OrderViewOf(r.order)})
	require.NoError(t, err)
	r.earmarked = got.Earmarked // the earmarked receipts have their own test; these compare the token and the stalls
	got.Earmarked = nil
	return got
}

// tokenReceipt stores a receipt of amount earmarked to the order (pending), recorded at, and returns it.
func (r *tokenReads) tokenReceipt(t *testing.T, amount int64, at time.Time) *receipt.Receipt {
	t.Helper()
	r.seq++
	rc, err := receipt.New(receipt.NewInput{ID: receipt.ID(uuid.NewString()), TenantID: r.tid, NumberSeq: r.seq, CustomerLeadID: r.lead,
		AmountPaise: amount, Method: payment.MethodUPI, ReceivedOn: r.at, OrderID: r.order.ID().String(), By: r.by, Now: at})
	require.NoError(t, err)
	require.NoError(t, r.receipts.Add(t.Context(), rc))
	return rc
}

// A receipt waiting for the order's answer is the order's token, pending, and stalls after the saga's stall time; once
// the order holds it and is invoiced it is applying; once applied, applied_paise is what reached the invoice (F12: a
// capped application shows less than the receipt's amount).
func TestOrderToken_AReceiptFromPendingToApplied(t *testing.T) {
	t.Parallel()
	r := newTokenReads(t)
	require.Equal(t, query.OrderTokenResult{}, r.read(t), "no token yet")

	rc := r.tokenReceipt(t, 30_000, r.at)
	want := query.OrderTokenView{Kind: "receipt", ReceiptID: rc.ID().String(), Number: "RCT-0007", AmountPaise: 30_000, Earmark: "pending"}
	require.Equal(t, query.OrderTokenResult{Token: &want}, r.read(t))
	r.clock = r.at.Add(messaging.SagaStallAfter)
	want.Stalled = true
	require.Equal(t, query.OrderTokenResult{Token: &want, StalledReceipts: []query.StalledReceiptView{
		{ReceiptID: rc.ID().String(), Number: "RCT-0007", Earmark: "pending", Since: r.at}}}, r.read(t),
		"a pending token is visible and stalls, never times out")

	require.True(t, rc.HoldEarmark(r.at))
	require.NoError(t, r.order.RecordToken(order.TokenRef{Kind: order.TokenReceipt, ID: rc.ID().String()}, r.by, r.at))
	r.clock = r.at
	want.Earmark, want.Stalled = "held", false
	require.Equal(t, query.OrderTokenResult{Token: &want}, r.read(t), "held before the invoice: not applying")

	require.NoError(t, r.order.Confirm(order.ConfirmInput{Actor: r.by, Now: r.at, ReservationRequestID: uuid.NewString()}))
	require.NoError(t, ordertest.Pack(r.order, r.by, r.at))
	invoiceID := uuid.NewString()
	require.NoError(t, r.order.AttachInvoice(invoiceID, r.by, r.at))
	want.Applying = true
	require.Equal(t, query.OrderTokenResult{Token: &want}, r.read(t))
	r.clock = r.at.Add(messaging.SagaStallAfter)
	stalled := want
	stalled.Stalled = true
	require.Equal(t, query.OrderTokenResult{Token: &stalled, StalledReceipts: []query.StalledReceiptView{
		{ReceiptID: rc.ID().String(), Number: "RCT-0007", Earmark: "held", Since: r.at}}}, r.read(t), "an application that waits stalls")
	require.NoError(t, rc.RestartApplication(r.clock)) // Try again: the clock restarts
	require.Equal(t, query.OrderTokenResult{Token: &want}, r.read(t), "an application asked for again waits afresh")
	r.clock = r.clock.Add(messaging.SagaStallAfter)
	require.True(t, r.read(t).Token.Stalled, "and stalls again after the stall time")

	_, moved := rc.ApplyEarmark(20_000, r.at)
	require.True(t, moved)
	batch, err := creditapplication.NewBatch(creditapplication.NewInput{TenantID: r.tid, PartyID: r.lead, SourceKind: creditapplication.SourceReceipt,
		SourceID: rc.ID().String(), AppliedOn: r.at, Lines: []creditapplication.Line{{TargetKind: creditapplication.TargetInvoice, TargetID: invoiceID,
			AmountPaise: 20_000}}, Author: creditapplication.Author{MembershipID: r.by}, Now: r.at,
		NewID: func() creditapplication.ID { return creditapplication.ID(uuid.NewString()) }})
	require.NoError(t, err)
	require.NoError(t, r.apps.Add(t.Context(), batch))
	want.Earmark, want.Applying, want.AppliedPaise = "applied", false, 20_000
	require.Equal(t, query.OrderTokenResult{Token: &want}, r.read(t), "applied: 20,000 of the 30,000 reached the invoice")
}

// Task 7 review I1: every receipt still earmarked to the order (pending, or held while its application waits) that has
// waited past the saga's stall time is reported, not only the token's: here a cheque paid the token, and a receipt
// recorded for the order waits for its refusal to be handled.
func TestOrderToken_EveryStalledEarmarkedReceiptIsReported(t *testing.T) {
	t.Parallel()
	r := newTokenReads(t)
	c, err := cheque.New(cheque.NewInput{ID: cheque.ID(uuid.NewString()), TenantID: r.tid, CustomerLeadID: r.lead, Number: "004701",
		DraweeBank: "HDFC Bank", DrawerName: "Sharma Medicos", AmountPaise: 25_000, ChequeDate: r.at, ReceivedOn: r.at, CreatedBy: r.by, Now: r.at,
		Allocations: []cheque.Allocation{{OrderID: r.order.ID().String(), AmountPaise: 25_000, By: r.by}}})
	require.NoError(t, err)
	require.NoError(t, r.cheques.Add(t.Context(), c))
	paid, err := payment.New(payment.NewInput{ID: payment.ID(uuid.NewString()), TenantID: r.tid, OrderID: r.order.ID(), Kind: payment.KindFull,
		Method: payment.MethodCheque, AmountPaise: 25_000, ReceivedAt: r.at, RecordedAt: r.at, RecordedByMembership: r.by,
		ChequeID: c.ID().String(), ChequePresentation: 1})
	require.NoError(t, err)
	require.NoError(t, r.payments.Add(t.Context(), paid))
	require.NoError(t, r.order.RecordToken(order.TokenRef{Kind: order.TokenChequePayment, ID: paid.ID().String()}, r.by, r.at))
	old := r.tokenReceipt(t, 10_000, r.at)
	r.tokenReceipt(t, 5_000, r.at.Add(time.Hour)) // recorded later: not stalled yet

	r.clock = r.at.Add(messaging.SagaStallAfter)
	got := r.read(t)
	require.Equal(t, "cheque_payment", got.Token.Kind)
	require.False(t, got.Token.Stalled)
	require.Equal(t, []query.StalledReceiptView{{ReceiptID: old.ID().String(), Number: old.Number(), Earmark: "pending", Since: r.at}},
		got.StalledReceipts, "the pending receipt behind the cheque's token is seen")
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
	require.Equal(t, query.OrderTokenResult{Token: &want}, r.read(t))

	require.NoError(t, r.order.Confirm(order.ConfirmInput{Actor: r.by, Now: r.at, ReservationRequestID: uuid.NewString()}))
	line(payment.KindChequeReturn)
	want.AmountPaise = 0
	require.Equal(t, query.OrderTokenResult{Token: &want}, r.read(t), "the ref is not live money")
}

// The receipts earmarked to the order (pending or held) are listed with their number and amount, for the order read's
// held money; a cancelled one is not earmarked.
func TestOrderToken_ListsTheEarmarkedReceipts(t *testing.T) {
	t.Parallel()
	r := newTokenReads(t)
	r.read(t)
	require.Empty(t, r.earmarked)
	rc := r.tokenReceipt(t, 30_000, r.at)
	r.read(t)
	require.Equal(t, []query.HeldReceiptView{{ID: rc.ID().String(), Number: "RCT-0007", AmountPaise: 30_000}}, r.earmarked)
}
