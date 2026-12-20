package command_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote/creditnotetest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber/documentnumbertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice/invoicetest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber/invoicenumbertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment/paymenttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
)

// seedOrderRow stores a bare order, the row a credit note's invoice hangs off
// (the mint handler row-locks it to serialise notes on one invoice).
func seedOrderRow(t *testing.T, orders *ordertest.FakeRepository, tid tenant.ID) order.ID {
	t.Helper()
	actor := membership.ID(uuid.NewString())
	o, err := order.New(order.NewInput{NumberSeq: 1,
		ID: oID(), TenantID: tid, ApprovedQuotationID: quotation.ID(uuid.NewString()),
		CustomerLeadID: quotation.CustomerLeadID(uuid.NewString()),
		ConfirmedItems: []quotation.LineItem{{
			ProductID: uuid.NewString(), SKU: "S", Quantity: 1, UnitMrpPaise: 100, UnitSalePaise: 100, GstRateBps: 0,
		}},
		CreatedByMembershipID: actor, Now: now(), TaxRule: gsttax.Sales{}, TaxBasis: quotationtest.Within,
	})
	require.NoError(t, err)
	require.NoError(t, orders.Add(t.Context(), o))
	return o.ID()
}

// seedInvoice stores an invoice (and its order) with the given grand total.
func seedInvoice(t *testing.T, invoices *invoicetest.FakeRepository, orders *ordertest.FakeRepository, alloc *invoicenumbertest.FakeAllocator, tid tenant.ID, grandTotal int64) *invoice.Invoice {
	t.Helper()
	num, err := alloc.Allocate(t.Context(), tid, now(), invoicenumber.KindInvoice)
	require.NoError(t, err)
	inv, err := invoice.New(invoice.NewInput{
		TermsDays: 30, DueOn: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
		ID: invID(), TenantID: tid, OrderID: seedOrderRow(t, orders, tid), Number: num,
		Buyer: invoice.Buyer{LeadID: uuid.NewString(), Name: "City Medicos"},
		LineItems: []quotation.LineItem{{
			ProductID: uuid.NewString(), SKU: "S", Quantity: 1, UnitSalePaise: grandTotal, GstRateBps: 0, HSN: "3004",
		}},
		Totals: quotation.Totals{SubtotalPaise: grandTotal, GrandTotalPaise: grandTotal}, TaxRule: gsttax.Sales{}, TaxBasis: quotationtest.Within,
		IssuedAt: now(), Issuer: invoice.Issuer{MembershipID: membership.ID(uuid.NewString())},
	})
	require.NoError(t, err)
	require.NoError(t, invoices.Add(t.Context(), inv))
	return inv
}

// C12: credit notes are capped at the invoice total, counting the notes
// already issued; a refused note writes nothing.
func TestMintCreditNote_CappedAtInvoiceTotal(t *testing.T) {
	t.Parallel()
	tid := tenant.ID(uuid.NewString())
	actor := membership.ID(uuid.NewString())
	notes := creditnotetest.NewFakeRepository()
	invoices := invoicetest.NewFakeRepository()
	orders := ordertest.NewFakeRepository()
	alloc := invoicenumbertest.NewFakeAllocator()
	inv := seedInvoice(t, invoices, orders, alloc, tid, 100000)
	mint := command.NewMintCreditNoteHandler(fakeUoW{}, &fakeMoneyLock{}, orders, command.MintCreditNoteDeps{CreditNotes: notes, Invoices: invoices, Allocator: alloc, Now: now, NewCreditNoteID: cnID})
	do := func(amount int64) error {
		_, err := mint.Handle(t.Context(), command.MintCreditNoteCommand{
			TenantID: tid, InvoiceID: inv.ID(), Kind: "credit_note", Reason: "return",
			Lines: []creditnote.LineRequest{{Line: 0, TaxablePaise: amount}}, IssuedByMembership: actor,
		})
		return err
	}

	require.ErrorIs(t, do(100001), creditnote.ErrExceedsInvoice, "one paise over the invoice")
	require.Empty(t, notes.Store, "a refused note must write nothing")

	require.NoError(t, do(60000))
	require.ErrorIs(t, do(40001), creditnote.ErrExceedsInvoice, "counts the note already issued")
	require.Len(t, notes.Store, 1)

	require.NoError(t, do(40000), "exactly the remainder is allowed")
	require.ErrorIs(t, do(1), creditnote.ErrExceedsInvoice, "nothing left")
	require.Len(t, notes.Store, 2)
}

// A credit note against an invoice that does not exist is not-found, not a
// database foreign-key failure.
func TestMintCreditNote_UnknownInvoice(t *testing.T) {
	t.Parallel()
	tid := tenant.ID(uuid.NewString())
	mint := command.NewMintCreditNoteHandler(fakeUoW{}, &fakeMoneyLock{}, ordertest.NewFakeRepository(), command.MintCreditNoteDeps{
		CreditNotes: creditnotetest.NewFakeRepository(), Invoices: invoicetest.NewFakeRepository(), Allocator: invoicenumbertest.NewFakeAllocator(), Now: now, NewCreditNoteID: cnID,
	})
	_, err := mint.Handle(t.Context(), command.MintCreditNoteCommand{
		TenantID: tid, InvoiceID: invoice.ID(uuid.NewString()), Kind: "credit_note", Reason: "r",
		Lines: []creditnote.LineRequest{{Line: 0, TaxablePaise: 1}}, IssuedByMembership: membership.ID(uuid.NewString()),
	})
	require.ErrorIs(t, err, invoice.ErrNotFound)
}

func approvedOrder(t *testing.T, orders *ordertest.FakeRepository, tid tenant.ID, actor membership.ID) order.ID {
	t.Helper()
	ctx := t.Context()
	quotes := quotationtest.NewFakeRepository()
	numbers := documentnumbertest.NewFakeAllocator()
	quoteID, err := newCreateQuote(quotes, numbers).Handle(ctx, command.CreateQuotationCommand{
		TenantID: tid, CustomerLeadID: uuid.NewString(),
		Items: []command.QuotationLine{sampleItem()}, CreatedByMembershipID: actor,
	})
	require.NoError(t, err)
	appr, err := newApproveQuote(quotes, orders, numbers).Handle(ctx, command.ApproveQuotationCommand{
		TenantID: tid, QuotationID: quoteID, ApprovedByMembership: actor,
	})
	require.NoError(t, err)
	return appr.OrderID
}

// Plan 2 Task 13: money received by hand is a receipt and a full payment is a cheque clearance's, so the payments route
// records refunds only: a token, a full payment or a cheque return by hand is payment.ErrInvalid (422), and nothing is
// written.
func TestRecordPayment_OnlyARefundIsRecordedByHand(t *testing.T) {
	t.Parallel()
	tid := tenant.ID(uuid.NewString())
	actor := membership.ID(uuid.NewString())
	orders := ordertest.NewFakeRepository()
	payments := paymenttest.NewFakeRepository()
	orderID := approvedOrder(t, orders, tid, actor)
	h := command.NewRecordPaymentHandler(fakeUoW{}, &fakeMoneyLock{}, orders, payments, fixedFacts{}, now, fakeTerms{days: 30}, payID)

	for _, kind := range []string{"token", string(payment.KindFull), string(payment.KindChequeReturn)} {
		_, err := h.Handle(t.Context(), command.RecordPaymentCommand{
			TenantID: tid, OrderID: orderID, Kind: kind, Method: "upi", AmountPaise: 100, RecordedByMembership: actor,
		})
		require.ErrorIs(t, err, payment.ErrInvalid, kind)
	}
	require.Empty(t, payments.Store)
}

// A payment needs an order: orders.payments has no foreign key, so an unknown
// order id (or another tenant's order) used to be stored as an orphan row.
func TestRecordPayment_UnknownOrderIsRefusedAndWritesNothing(t *testing.T) {
	t.Parallel()
	tid := tenant.ID(uuid.NewString())
	orders := ordertest.NewFakeRepository()
	payments := paymenttest.NewFakeRepository()
	otherTenantsOrder := seedOrderRow(t, orders, tenant.ID(uuid.NewString()))
	h := command.NewRecordPaymentHandler(fakeUoW{}, &fakeMoneyLock{}, orders, payments, fixedFacts{}, now, fakeTerms{days: 30}, payID)

	for name, orderID := range map[string]order.ID{"unknown id": oID(), "another tenant's order": otherTenantsOrder} {
		_, err := h.Handle(t.Context(), command.RecordPaymentCommand{
			TenantID: tid, OrderID: orderID, Kind: "refund", Method: "upi", AmountPaise: 100,
			RecordedByMembership: membership.ID(uuid.NewString()),
		})
		require.ErrorIs(t, err, order.ErrNotFound, name)
	}
	require.Empty(t, payments.Store)
}

// countingInvoices counts the invoice reads by id.
type countingInvoices struct {
	*invoicetest.FakeRepository
	reads int
}

func (c *countingInvoices) GetByID(ctx context.Context, tid tenant.ID, id invoice.ID) (*invoice.Invoice, error) {
	c.reads++
	return c.FakeRepository.GetByID(ctx, tid, id)
}

// Task 3 review M4: a credit note reads its invoice once: the read that names the customer to lock is the one the note
// is priced against (an invoice never changes once issued).
func TestMintCreditNote_ReadsTheInvoiceOnce(t *testing.T) {
	t.Parallel()
	tid := tenant.ID(uuid.NewString())
	invoices := &countingInvoices{FakeRepository: invoicetest.NewFakeRepository()}
	orders := ordertest.NewFakeRepository()
	alloc := invoicenumbertest.NewFakeAllocator()
	inv := seedInvoice(t, invoices.FakeRepository, orders, alloc, tid, 100000)
	mint := command.NewMintCreditNoteHandler(fakeUoW{}, &fakeMoneyLock{}, orders, command.MintCreditNoteDeps{
		CreditNotes: creditnotetest.NewFakeRepository(), Invoices: invoices, Allocator: alloc, Now: now, NewCreditNoteID: cnID,
	})
	_, err := mint.Handle(t.Context(), command.MintCreditNoteCommand{
		TenantID: tid, InvoiceID: inv.ID(), Kind: "credit_note", Reason: "return",
		Lines: []creditnote.LineRequest{{Line: 0, TaxablePaise: 500}}, IssuedByMembership: membership.ID(uuid.NewString()),
	})
	require.NoError(t, err)
	require.Equal(t, 1, invoices.reads)
}

// AC3b part 3 item 5: a refund may name the day it was paid (paid_on). The day is stored as the payment's received_at (the
// civil day, midnight UTC, as a cancel's refund day is); absent is now; a day after the company's business day is
// date_in_future; a refund is never dated before the newest of the money it pays back came in (before_money), the rule of a
// receipt cancel's refund.
func TestRecordPayment_ARefundMayNameTheDayItWasPaid(t *testing.T) {
	t.Parallel()
	tid := tenant.ID(uuid.NewString())
	actor := membership.ID(uuid.NewString())
	today := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC) // now() is noon of it, offset 0
	facts := order.MoneyFacts{NetPaymentsPaise: 80000, NewestAppliedOn: today.AddDate(0, 0, -2)}
	record := func(paidOn time.Time) (*paymenttest.FakeRepository, error) {
		orders := ordertest.NewFakeRepository()
		payments := paymenttest.NewFakeRepository()
		orderID := approvedOrder(t, orders, tid, actor)
		h := command.NewRecordPaymentHandler(fakeUoW{}, &fakeMoneyLock{}, orders, payments, fixedFacts{facts}, now, fakeTerms{days: 30}, payID)
		_, err := h.Handle(t.Context(), command.RecordPaymentCommand{TenantID: tid, OrderID: orderID, Kind: "refund", Method: "upi",
			AmountPaise: 100, PaidOn: paidOn, RecordedByMembership: actor})
		return payments, err
	}

	payments, err := record(today.AddDate(0, 0, -1))
	require.NoError(t, err)
	require.Len(t, payments.Store, 1)
	for _, p := range payments.Store {
		require.True(t, today.AddDate(0, 0, -1).Equal(p.ReceivedAt()), "received_at is the day it was paid: %s", p.ReceivedAt())
	}

	payments, err = record(time.Time{})
	require.NoError(t, err)
	for _, p := range payments.Store {
		require.True(t, now().Equal(p.ReceivedAt()), "no day named: now")
	}

	_, err = record(today.AddDate(0, 0, 1))
	require.ErrorIs(t, err, command.ErrFutureDate)
	var field *command.FieldError
	require.ErrorAs(t, err, &field)
	require.Equal(t, "paid_on", field.Field)
	require.Equal(t, "date_in_future", field.Reason)

	_, err = record(today.AddDate(0, 0, -3))
	require.ErrorIs(t, err, command.ErrRefundBeforeMoney)
	require.ErrorAs(t, err, &field)
	require.Equal(t, "before_money", field.Reason)
}

// AC3b fix wave m2: a refund's paid_on is a business day of the company's own offset, so the instant stored is the day's start
// there (never 00:00 UTC, which belongs to the day before west of UTC), or now when the day is today.
func TestRecordPayment_ARefundDayIsStoredAsTheBusinessDaysStartInTheCompanysOffset(t *testing.T) {
	t.Parallel()
	tid := tenant.ID(uuid.NewString())
	actor := membership.ID(uuid.NewString())
	const west = -300 // five hours west of UTC: noon UTC is 07:00 on the same business day
	record := func(paidOn time.Time) *paymenttest.FakeRepository {
		orders := ordertest.NewFakeRepository()
		payments := paymenttest.NewFakeRepository()
		orderID := approvedOrder(t, orders, tid, actor)
		h := command.NewRecordPaymentHandler(fakeUoW{}, &fakeMoneyLock{}, orders, payments, fixedFacts{order.MoneyFacts{NetPaymentsPaise: 80000}}, now, fakeTerms{days: 30, offset: west}, payID)
		_, err := h.Handle(t.Context(), command.RecordPaymentCommand{TenantID: tid, OrderID: orderID, Kind: "refund", Method: "upi", AmountPaise: 100, PaidOn: paidOn, RecordedByMembership: actor})
		require.NoError(t, err)
		return payments
	}
	for _, p := range record(time.Date(2026, 5, 31, 0, 0, 0, 0, time.UTC)).Store {
		require.Equal(t, time.Date(2026, 5, 31, 5, 0, 0, 0, time.UTC), p.ReceivedAt().UTC(), "the day's start at UTC-05:00")
		require.Equal(t, time.Date(2026, 5, 31, 0, 0, 0, 0, time.UTC), expiry.BusinessDay(p.ReceivedAt(), west), "and that instant is on the day named")
	}
	for _, p := range record(time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)).Store {
		require.True(t, now().Equal(p.ReceivedAt()), "today: now")
	}
}
