package query_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pagination/bindtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
)

// applicationRows answers fixed rows, records the filter and the limit it was read with, and the documents it was asked
// to number.
type applicationRows struct {
	rows    []query.CreditApplicationRow
	asked   *query.CreditApplicationFilter
	limit   int
	numbers map[query.CreditDocument]string
	named   [][]query.CreditDocument
}

func (a *applicationRows) ListCreditApplications(_ context.Context, _ tenant.ID, f query.CreditApplicationFilter, _ pagination.Cursor,
	limit int) ([]query.CreditApplicationRow, error) {
	a.asked, a.limit = &f, limit
	return append([]query.CreditApplicationRow(nil), a.rows[:min(limit, len(a.rows))]...), nil
}

func (a *applicationRows) CreditDocumentNumbers(_ context.Context, _ tenant.ID, docs []query.CreditDocument) (map[query.CreditDocument]string, error) {
	a.named = append(a.named, docs)
	out := map[query.CreditDocument]string{}
	for _, d := range docs {
		if n, ok := a.numbers[d]; ok {
			out[d] = n
		}
	}
	return out, nil
}

// creditListBooks is one company: the books' customer (the caller's), a peer's customer, a receipt and two bills of
// each, and the list handler over them.
type creditListBooks struct {
	*receiptBooks
	hidden                     string
	myReceipt, theirReceipt    string
	myBill, theirBill, invoice creditapplication.DocRef
	rows                       *applicationRows
	reads                      *int
}

func newCreditListBooks(t *testing.T) creditListBooks {
	t.Helper()
	b := creditListBooks{receiptBooks: newReceiptBooks(), hidden: uuid.NewString(), rows: &applicationRows{}, reads: new(int)}
	b.leads.assignee[b.hidden] = scopePeer
	receiptOf := func(lead string) string {
		r, err := receipt.New(receipt.NewInput{ID: receipt.ID(uuid.NewString()), TenantID: b.tid, NumberSeq: 1, CustomerLeadID: lead, AmountPaise: 1_000,
			Method: payment.MethodUPI, ReceivedOn: receiptsClock.Truncate(24 * time.Hour), By: b.by, Now: receiptsClock})
		require.NoError(t, err)
		require.NoError(t, b.receipts.Add(t.Context(), r))
		return r.ID().String()
	}
	b.myReceipt, b.theirReceipt = receiptOf(b.lead), receiptOf(b.hidden)
	b.myBill = creditapplication.DocRef{Kind: creditapplication.TargetOpening, ID: uuid.NewString()}
	b.theirBill = creditapplication.DocRef{Kind: creditapplication.TargetOpening, ID: uuid.NewString()}
	b.invoice = creditapplication.DocRef{Kind: creditapplication.TargetInvoice, ID: uuid.NewString()}
	return b
}

func (b creditListBooks) handler() query.ListCreditApplicationsHandler {
	return query.NewListCreditApplicationsHandler(b.rows, b.receipts, docParties{reads: b.reads, party: map[creditapplication.DocRef]string{
		b.myBill: b.lead, b.theirBill: b.hidden, b.invoice: b.lead}}, b.leads)
}

func (b creditListBooks) list(t *testing.T, f query.CreditApplicationFilter, scope leadscope.Scope) (pagination.Page[query.CreditApplicationRow], error) {
	t.Helper()
	return b.handler().Handle(t.Context(), query.ListCreditApplicationsQuery{TenantID: b.tid, Filter: f, Scope: scope, PageSize: 2})
}

// The list is of one thing: a customer's entries, a source's or a target's. None, or more than one at once, is
// ErrInvalidFilter before anything is read; exactly one reaches the reader as it was asked, one row past the page.
func TestListCreditApplications_ExactlyOneFilter(t *testing.T) {
	t.Parallel()
	b := newCreditListBooks(t)
	id := uuid.NewString()
	for name, f := range map[string]query.CreditApplicationFilter{
		"none":              {},
		"party and source":  {PartyID: id, SourceID: id},
		"party and target":  {PartyID: id, TargetID: id},
		"source and target": {SourceID: id, TargetID: id},
		"all three":         {PartyID: id, SourceID: id, TargetID: id},
	} {
		_, err := b.list(t, f, leadscope.All())
		require.ErrorIs(t, err, query.ErrInvalidFilter, name)
		require.Nil(t, b.rows.asked, "%s: nothing is read", name)
	}
	for _, f := range []query.CreditApplicationFilter{{PartyID: b.lead}, {SourceID: b.myReceipt}, {TargetID: b.myBill.ID}} {
		_, err := b.list(t, f, leadscope.All())
		require.NoError(t, err)
		require.Equal(t, f, *b.rows.asked)
		require.Equal(t, 3, b.rows.limit, "a page of 2 reads one row more, for has_more")
	}
}

// ADR 0075 opacity: the filter's customer is probed before the list is read. A party, a source or a target of a
// customer outside the caller's lead scope is as one that is not there: ErrCustomerNotFound, ErrCreditSourceNotFound or
// ErrCreditTargetNotFound, nothing read. A source is a receipt, an opening or an invoice; a target an invoice or an
// opening. Not there is the same answer for a caller who sees the whole company; a lookup's fault is never a not-found.
func TestListCreditApplications_ProbesTheFiltersCustomer(t *testing.T) {
	t.Parallel()
	b := newCreditListBooks(t)
	me := scopeOf(t, leadscope.Input{MembershipID: scopeMe})
	for _, c := range []struct {
		name   string
		filter query.CreditApplicationFilter
		scope  leadscope.Scope
		want   error
	}{
		{"my customer", query.CreditApplicationFilter{PartyID: b.lead}, me, nil},
		{"a peer's customer", query.CreditApplicationFilter{PartyID: b.hidden}, me, query.ErrCustomerNotFound},
		{"a customer not there", query.CreditApplicationFilter{PartyID: uuid.NewString()}, me, query.ErrCustomerNotFound},
		{"a customer not there, to the whole company", query.CreditApplicationFilter{PartyID: uuid.NewString()}, leadscope.All(), query.ErrCustomerNotFound},
		{"my receipt", query.CreditApplicationFilter{SourceID: b.myReceipt}, me, nil},
		{"a peer's receipt", query.CreditApplicationFilter{SourceID: b.theirReceipt}, me, query.ErrCreditSourceNotFound},
		{"a peer's receipt, to the whole company", query.CreditApplicationFilter{SourceID: b.theirReceipt}, leadscope.All(), nil},
		{"my invoice as a source", query.CreditApplicationFilter{SourceID: b.invoice.ID}, me, nil},
		{"my opening as a source", query.CreditApplicationFilter{SourceID: b.myBill.ID}, me, nil},
		{"a peer's opening as a source", query.CreditApplicationFilter{SourceID: b.theirBill.ID}, me, query.ErrCreditSourceNotFound},
		{"a source not there, to the whole company", query.CreditApplicationFilter{SourceID: uuid.NewString()}, leadscope.All(), query.ErrCreditSourceNotFound},
		{"my bill", query.CreditApplicationFilter{TargetID: b.myBill.ID}, me, nil},
		{"my invoice", query.CreditApplicationFilter{TargetID: b.invoice.ID}, me, nil},
		{"a peer's bill", query.CreditApplicationFilter{TargetID: b.theirBill.ID}, me, query.ErrCreditTargetNotFound},
		{"a receipt is never a target", query.CreditApplicationFilter{TargetID: b.myReceipt}, leadscope.All(), query.ErrCreditTargetNotFound},
		{"a target not there, to the whole company", query.CreditApplicationFilter{TargetID: uuid.NewString()}, leadscope.All(), query.ErrCreditTargetNotFound},
	} {
		b.rows.asked = nil
		_, err := b.list(t, c.filter, c.scope)
		if c.want == nil {
			require.NoError(t, err, c.name)
			require.NotNil(t, b.rows.asked, "%s: read", c.name)
			continue
		}
		require.ErrorIs(t, err, c.want, c.name)
		require.Nil(t, b.rows.asked, "%s: nothing read", c.name)
	}

	failing := query.NewListCreditApplicationsHandler(b.rows, b.receipts, docParties{reads: b.reads}, &leadsFake{err: errors.New("the directory is down")})
	_, err := failing.Handle(t.Context(), query.ListCreditApplicationsQuery{TenantID: b.tid, Filter: query.CreditApplicationFilter{PartyID: b.lead},
		Scope: leadscope.All()})
	require.Error(t, err)
	require.NotErrorIs(t, err, query.ErrCustomerNotFound, "a lookup's fault is never a not-found")
}

// The numbers of a page's documents are read once for the page, each document named once, never for the row read past
// the page (review M8): the source's (RCT-0001, an opening's own, an invoice's) and the target's.
func TestListCreditApplications_NumbersThePageOnly(t *testing.T) {
	t.Parallel()
	b := newCreditListBooks(t)
	rct := query.CreditDocument{Kind: string(creditapplication.SourceReceipt), ID: b.myReceipt}
	bill := query.CreditDocument{Kind: string(creditapplication.TargetOpening), ID: b.myBill.ID}
	inv := query.CreditDocument{Kind: string(creditapplication.TargetInvoice), ID: b.invoice.ID}
	past := query.CreditDocument{Kind: string(creditapplication.TargetInvoice), ID: uuid.NewString()}
	row := func(target query.CreditDocument, at time.Time) query.CreditApplicationRow {
		return query.CreditApplicationRow{ID: uuid.NewString(), PartyID: b.lead, SourceKind: creditapplication.SourceReceipt, SourceID: rct.ID,
			TargetKind: creditapplication.TargetKind(target.Kind), TargetID: target.ID, AmountPaise: 100, CreatedAt: at}
	}
	b.rows.rows = []query.CreditApplicationRow{row(bill, receiptsClock), row(inv, receiptsClock.Add(-time.Minute)), row(past, receiptsClock.Add(-2*time.Minute))}
	b.rows.numbers = map[query.CreditDocument]string{rct: "RCT-0007", bill: "OLD-1", inv: "INV/2026-27/0003", past: "INV/2026-27/0001"}

	page, err := b.list(t, query.CreditApplicationFilter{SourceID: b.myReceipt}, leadscope.All())
	require.NoError(t, err)
	require.True(t, page.HasMore)
	bindtest.Opens(t, page.NextCursor, pagination.BindTenant(pagination.ListOrdersCreditApplications, b.tid))
	require.Len(t, page.Items, 2)
	require.Len(t, b.rows.named, 1, "one read of the numbers")
	require.ElementsMatch(t, []query.CreditDocument{rct, bill, inv}, b.rows.named[0], "the page's documents, each once; never the row past the page")
	require.Equal(t, []string{"RCT-0007", "RCT-0007"}, []string{page.Items[0].SourceNumber, page.Items[1].SourceNumber})
	require.Equal(t, []string{"OLD-1", "INV/2026-27/0003"}, []string{page.Items[0].TargetNumber, page.Items[1].TargetNumber})

	b.rows.rows, b.rows.named = nil, nil
	page, err = b.list(t, query.CreditApplicationFilter{PartyID: b.lead}, leadscope.All())
	require.NoError(t, err)
	require.NotNil(t, page.Items, "an empty page is an empty list")
	require.Empty(t, page.Items)
	require.Empty(t, b.rows.named, "nothing to number, nothing read")
}
