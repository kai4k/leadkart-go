package query_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote/creditnotetest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice/invoicetest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber/invoicenumbertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable/openingreceivabletest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
)

const (
	cnInvoiceID = "0190a000-0000-7000-8000-0000000000f1"
	cnLead      = "0190a000-0000-7000-8000-0000000000a1"
)

// invoiceWithNotes seeds an invoice on the order and credit notes of the given amounts, issued one hour
// apart in the order given (so "oldest first" is the order of the slice).
func invoiceWithNotes(t *testing.T, orderID order.ID, amounts ...int64) (*invoicetest.FakeRepository, *creditnotetest.FakeRepository) {
	t.Helper()
	invoices, notes := invoicetest.NewFakeRepository(), creditnotetest.NewFakeRepository()
	issued := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	no := invoicenumbertest.Number(invoicenumber.KindInvoice, "2026-27", 1)
	inv, err := invoice.New(invoice.NewInput{
		Seller:    invoice.Seller{GSTIN: "29ABCDE1234F1Z5"},
		TermsDays: 30, DueOn: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
		ID: cnInvoiceID, TenantID: scopeTenant, OrderID: orderID, Number: no,
		Buyer:     invoice.Buyer{LeadID: "l1", Name: "City Medicos"},
		LineItems: []quotation.LineItem{{ProductID: "p", SKU: "S", Description: "d", Quantity: 1, UnitMrpPaise: 10000, UnitSalePaise: 10000, GstRateBps: 1800, HSN: "30049099"}},
		Totals:    quotation.Totals{SubtotalPaise: 10000, Tax: quotation.Tax{CGST: 900, SGST: 900}, GrandTotalPaise: 11800}, TaxRule: gsttax.Sales{}, TaxBasis: quotationtest.Within,
		IssuedAt: issued, Issuer: invoice.Issuer{MembershipID: scopeMe},
	})
	require.NoError(t, err)
	require.NoError(t, invoices.Add(t.Context(), inv))
	for i, amount := range amounts {
		n := invoicenumbertest.Number(invoicenumber.KindCreditNote, "2026-27", int64(i+1))
		cn, err := creditnote.New(creditnote.NewInput{
			ID: creditnote.ID("0190a000-0000-7000-8000-00000000c0" + string(rune('1'+i))), TenantID: scopeTenant, InvoiceID: inv.ID(), Number: n,
			Kind: invoicenumber.KindCreditNote, Reason: "damaged in transit",
			Credit: creditnote.Credit{
				Lines:        []creditnote.Line{{Line: 0, ProductID: "p", HSN: "30049099", GSTRateBps: 1800, TaxablePaise: amount}},
				TaxablePaise: amount, AmountPaise: amount,
			},
			IssuedAt: issued.Add(time.Duration(i+1) * time.Hour), IssuedByMembership: scopeMe,
		})
		require.NoError(t, err)
		require.NoError(t, notes.Add(t.Context(), cn))
	}
	return invoices, notes
}

// LB-9: the credit notes of an order, oldest first, inside the order's lead scope.
func TestListCreditNotesByOrder(t *testing.T) {
	t.Parallel()
	orders, orderID := newScopedOrder(t, cnLead)
	leads := &leadsFake{assignee: map[string]string{cnLead: scopeReport}}
	invoices, notes := invoiceWithNotes(t, orderID, 1000, 2500)
	h := query.NewListCreditNotesByOrderHandler(orders, invoices, notes, leads)
	inScope := scopeOf(t, leadscope.Input{MembershipID: scopeReport})

	got, err := h.Handle(t.Context(), query.ListCreditNotesByOrderQuery{TenantID: scopeTenant, OrderID: orderID, Scope: inScope})
	require.NoError(t, err)
	require.Len(t, got, 2)
	require.EqualValues(t, 1000, got[0].AmountPaise, "oldest first")
	require.EqualValues(t, 2500, got[1].AmountPaise)
	require.Equal(t, orderID.String(), got[0].OrderID)
	require.Equal(t, cnInvoiceID, got[0].InvoiceID)
	require.Equal(t, "CDN/26-27/00001", got[0].NumberDisplay)
	require.Equal(t, "damaged in transit", got[0].Reason)

	for name, scope := range map[string]leadscope.Scope{"a peer": scopeOf(t, leadscope.Input{MembershipID: scopePeer}), "the zero scope": {}} {
		_, err := h.Handle(t.Context(), query.ListCreditNotesByOrderQuery{TenantID: scopeTenant, OrderID: orderID, Scope: scope})
		require.ErrorIs(t, err, query.ErrOrderNotFound, name)
	}
	_, err = h.Handle(t.Context(), query.ListCreditNotesByOrderQuery{TenantID: scopeTenant, OrderID: "0190a000-0000-7000-8000-0000000000ee", Scope: inScope})
	require.ErrorIs(t, err, query.ErrOrderNotFound)
}

// The invoice read answers the invoice's per-HSN summary (GSTR-1's HSN table) as it was issued.
func TestGetInvoiceByOrder_AnswersThePerHSNSummary(t *testing.T) {
	t.Parallel()
	orders, orderID := newScopedOrder(t, cnLead)
	leads := &leadsFake{assignee: map[string]string{cnLead: scopeReport}}
	invoices, _ := invoiceWithNotes(t, orderID)
	got, err := query.NewGetInvoiceByOrderHandler(orders, invoices, creditnotetest.NewFakeRepository(), leads).Handle(t.Context(),
		query.GetInvoiceByOrderQuery{TenantID: scopeTenant, OrderID: orderID, Scope: scopeOf(t, leadscope.Input{MembershipID: scopeReport})})
	require.NoError(t, err)
	require.Equal(t, []query.TaxLineView{{HSNCode: "30049099", UQC: "PAC", Quantity: 1, GSTRateBps: 1800, TaxableValuePaise: 10000, CGSTPaise: 900, SGSTPaise: 900, TaxAmountPaise: 1800}},
		got.TaxLines)
}

// An order with no invoice yet has no credit notes: an empty list, not a 404.
func TestListCreditNotesByOrder_NoInvoiceIsAnEmptyList(t *testing.T) {
	t.Parallel()
	orders, orderID := newScopedOrder(t, cnLead)
	leads := &leadsFake{assignee: map[string]string{cnLead: scopeReport}}
	h := query.NewListCreditNotesByOrderHandler(orders, invoicetest.NewFakeRepository(), creditnotetest.NewFakeRepository(), leads)
	got, err := h.Handle(t.Context(), query.ListCreditNotesByOrderQuery{TenantID: scopeTenant, OrderID: orderID, Scope: scopeOf(t, leadscope.Input{MembershipID: scopeReport})})
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Empty(t, got)
}

func TestGetCreditNote(t *testing.T) {
	t.Parallel()
	orders, orderID := newScopedOrder(t, cnLead)
	leads := &leadsFake{assignee: map[string]string{cnLead: scopeReport}}
	invoices, notes := invoiceWithNotes(t, orderID, 1000)
	h := query.NewGetCreditNoteHandler(orders, invoices, notes, openingreceivabletest.NewFakeRepository(), leads)
	q := query.GetCreditNoteQuery{TenantID: scopeTenant, Scope: scopeOf(t, leadscope.Input{MembershipID: scopeReport})}
	for k := range notes.Store {
		q.CreditNoteID = k
	}

	got, err := h.Handle(t.Context(), q)
	require.NoError(t, err)
	require.EqualValues(t, 1000, got.AmountPaise)
	require.Equal(t, orderID.String(), got.OrderID)
	require.Equal(t, query.CreditNoteAgainstView{Kind: "invoice", ID: cnInvoiceID, Number: got.Against.Number, Date: time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)}, got.Against)
	require.NotEmpty(t, got.Against.Number)

	outside := q
	outside.Scope = scopeOf(t, leadscope.Input{MembershipID: scopePeer})
	_, err = h.Handle(t.Context(), outside)
	require.ErrorIs(t, err, query.ErrCreditNoteNotFound, "outside the scope")

	q.CreditNoteID = "0190a000-0000-7000-8000-0000000000ee"
	_, err = h.Handle(t.Context(), q)
	require.ErrorIs(t, err, query.ErrCreditNoteNotFound, "unknown")
}

// A reversed note and its debit note point at each other, read singly or as the order's list.
func TestCreditNoteReads_SayWhichNotesAreReversed(t *testing.T) {
	t.Parallel()
	orders, orderID := newScopedOrder(t, cnLead)
	leads := &leadsFake{assignee: map[string]string{cnLead: scopeReport}}
	invoices, notes := invoiceWithNotes(t, orderID, 1000)
	var original *creditnote.CreditNote
	for _, n := range notes.Store {
		original = n
	}
	debit, err := creditnote.NewReversal(original, creditnote.ReversalInput{
		ID: "0190a000-0000-7000-8000-00000000d001", Number: invoicenumbertest.Number(invoicenumber.KindDebitNote, "2026-27", 1),
		Reason: "wrong bill", IssuedAt: original.IssuedAt().Add(time.Hour), IssuedByMembership: scopeMe,
	})
	require.NoError(t, err)
	require.NoError(t, notes.Add(t.Context(), debit))
	scope := scopeOf(t, leadscope.Input{MembershipID: scopeReport})

	got, err := query.NewGetCreditNoteHandler(orders, invoices, notes, openingreceivabletest.NewFakeRepository(), leads).
		Handle(t.Context(), query.GetCreditNoteQuery{TenantID: scopeTenant, Scope: scope, CreditNoteID: original.ID()})
	require.NoError(t, err)
	require.True(t, got.Reversed)
	require.Empty(t, got.ReversesCreditNoteID)

	list, err := query.NewListCreditNotesByOrderHandler(orders, invoices, notes, leads).
		Handle(t.Context(), query.ListCreditNotesByOrderQuery{TenantID: scopeTenant, OrderID: orderID, Scope: scope})
	require.NoError(t, err)
	require.Len(t, list, 2)
	require.True(t, list[0].Reversed)
	require.False(t, list[1].Reversed)
	require.Equal(t, original.ID().String(), list[1].ReversesCreditNoteID)
}

// The wait for Inventory to give a note's goods back, and its refusal, are part of the note.
func TestGetCreditNote_SaysWhatInventoryAnsweredToAReversal(t *testing.T) {
	t.Parallel()
	orders, orderID := newScopedOrder(t, cnLead)
	leads := &leadsFake{assignee: map[string]string{cnLead: scopeReport}}
	invoices, notes := invoiceWithNotes(t, orderID, 1000)
	var id creditnote.ID
	for k := range notes.Store {
		id = k
	}
	asked := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	note := notes.Store[id]
	notes.Store[id] = creditnote.UnmarshalFromDB(creditnote.Snapshot{
		ID: note.ID(), TenantID: note.TenantID(), InvoiceID: note.InvoiceID(), Number: note.Number(), Kind: note.Kind(), Reason: note.Reason(), IssuedAt: note.IssuedAt(),
		Restock: creditnote.RestockFromDB(asked, asked, creditnote.Reversal{RequestID: "r1", RequestedAt: asked.Add(time.Hour), Refusal: "sold since"}),
	})

	got, err := query.NewGetCreditNoteHandler(orders, invoices, notes, openingreceivabletest.NewFakeRepository(), leads).
		Handle(t.Context(), query.GetCreditNoteQuery{TenantID: scopeTenant, Scope: scopeOf(t, leadscope.Input{MembershipID: scopeReport}), CreditNoteID: id})

	require.NoError(t, err)
	require.Equal(t, asked.Add(time.Hour), got.Restock.ReversalRequestedAt)
	require.Equal(t, "sold since", got.Restock.ReversalRefusal)
}

// A reversal Inventory has not answered past the stall time reads stalled; a refused one does not wait.
func TestGetCreditNote_AnUnansweredReversalReadsStalled(t *testing.T) {
	t.Parallel()
	orders, orderID := newScopedOrder(t, cnLead)
	leads := &leadsFake{assignee: map[string]string{cnLead: scopeReport}}
	invoices, notes := invoiceWithNotes(t, orderID, 1000)
	var id creditnote.ID
	for k := range notes.Store {
		id = k
	}
	asked := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	note := notes.Store[id]
	for refusal, want := range map[string]bool{"": true, "sold since": false} {
		notes.Store[id] = creditnote.UnmarshalFromDB(creditnote.Snapshot{
			ID: note.ID(), TenantID: note.TenantID(), InvoiceID: note.InvoiceID(), Number: note.Number(), Kind: note.Kind(), Reason: note.Reason(), IssuedAt: note.IssuedAt(),
			Restock: creditnote.RestockFromDB(asked, asked, creditnote.Reversal{RequestID: "r1", RequestedAt: asked, Refusal: refusal}),
		})

		got, err := query.NewGetCreditNoteHandler(orders, invoices, notes, openingreceivabletest.NewFakeRepository(), leads).
			Handle(t.Context(), query.GetCreditNoteQuery{TenantID: scopeTenant, Scope: scopeOf(t, leadscope.Input{MembershipID: scopeReport}), CreditNoteID: id})

		require.NoError(t, err)
		require.Equal(t, want, got.Restock.ReversalStalled, "refusal %q", refusal)
	}
}
