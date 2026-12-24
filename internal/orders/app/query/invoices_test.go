package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote/creditnotetest"
)

type fakeInvoices struct {
	rows      []query.InvoiceRowView
	gotQuery  query.InvoiceReadQuery
	gotLimit  int
	listCalls int
}

func (f *fakeInvoices) ListInvoices(_ context.Context, _ tenancy.ID, q query.InvoiceReadQuery, _ pagination.Cursor, limit int) ([]query.InvoiceRowView, error) {
	f.gotQuery, f.gotLimit, f.listCalls = q, limit, f.listCalls+1
	return append([]query.InvoiceRowView(nil), f.rows...), nil
}

func (f *fakeInvoices) CountInvoices(context.Context, tenancy.ID, query.InvoiceReadQuery, int) (int, error) {
	return len(f.rows), nil
}

// 00:10 IST on the 10th: the business date is the 10th although UTC is still the 9th.
var invoiceNow = time.Date(2026, 12, 9, 18, 40, 0, 0, time.UTC)

func invoiceHandler(rows query.InvoiceReader, leads query.LeadSource) query.ListInvoicesPageHandler {
	return query.NewListInvoicesPageHandler(rows, leads,
		query.WithPolicy(fixedPolicy{offset: 330}), query.WithClock(func() time.Time { return invoiceNow }))
}

func TestListInvoices_StatusFromTheReceivable(t *testing.T) {
	t.Parallel()
	rows := &fakeInvoices{rows: []query.InvoiceRowView{
		{ID: "open", DueOn: d("2026-12-10"), OutstandingPaise: 100},
		{ID: "overdue", DueOn: d("2026-12-09"), OutstandingPaise: 100},
		{ID: "paid", DueOn: d("2026-12-01"), OutstandingPaise: 0},
		{ID: "cancelled", DueOn: d("2026-12-01"), OutstandingPaise: 100, Cancelled: true},
	}}

	page, err := invoiceHandler(rows, &leadsFake{}).Handle(t.Context(), query.ListInvoicesPageQuery{TenantID: recTenant, Scope: leadscope.All()})

	require.NoError(t, err)
	got := map[string]query.InvoiceStatus{}
	for _, v := range page.Items {
		got[v.ID] = v.Status
	}
	require.Equal(t, map[string]query.InvoiceStatus{
		"open": query.InvoiceOpen, "overdue": query.InvoiceOverdue, "paid": query.InvoicePaid, "cancelled": query.InvoiceCancelled,
	}, got)
	require.Zero(t, page.Items[3].OutstandingPaise, "a cancelled invoice owes nothing")
	require.Equal(t, d("2026-12-10"), rows.gotQuery.Today)
	require.Equal(t, pagination.ClampPageSize(0)+1, rows.gotLimit, "asks for one row more than the page")
	require.Equal(t, listquery.Sort{Key: query.InvoiceSortIssued, Dir: listquery.Desc}, rows.gotQuery.Sort, "newest first by default")
}

func TestListInvoices_ScopeNarrows(t *testing.T) {
	t.Parallel()
	rows := &fakeInvoices{}
	leads := &leadsFake{assignee: map[string]string{"lead-1": scopeMe, "lead-2": scopePeer}}

	_, err := invoiceHandler(rows, leads).Handle(t.Context(), query.ListInvoicesPageQuery{TenantID: recTenant, Scope: leadscope.Resolve(leadscope.Input{MembershipID: scopeMe}, nil)})
	require.NoError(t, err)
	require.True(t, rows.gotQuery.RestrictToLeads)
	require.Equal(t, []string{"lead-1"}, rows.gotQuery.LeadIDs)

	// A caller who sees no lead gets an empty page without a read.
	calls := rows.listCalls
	page, err := invoiceHandler(rows, leads).Handle(t.Context(), query.ListInvoicesPageQuery{TenantID: recTenant, Scope: leadscope.Resolve(leadscope.Input{}, nil)})
	require.NoError(t, err)
	require.Empty(t, page.Items)
	require.NotNil(t, page.Items)
	require.Equal(t, calls, rows.listCalls)
}

func TestListInvoices_IssuedDaysAreBusinessDays(t *testing.T) {
	t.Parallel()
	rows := &fakeInvoices{}
	day := d("2026-12-10")

	_, err := invoiceHandler(rows, &leadsFake{}).Handle(t.Context(), query.ListInvoicesPageQuery{
		TenantID: recTenant, Scope: leadscope.All(), Filter: query.InvoiceListFilter{IssuedFrom: &day, IssuedTo: &day},
	})

	require.NoError(t, err)
	require.Equal(t, time.Date(2026, 12, 9, 18, 30, 0, 0, time.UTC), rows.gotQuery.IssuedFrom.UTC())
	require.Equal(t, time.Date(2026, 12, 10, 18, 30, 0, 0, time.UTC), rows.gotQuery.IssuedTo.UTC())
}

// An exact number is served by the number_seq index: the serial at its end narrows, the text decides.
func TestListInvoices_ExactNumberCarriesItsSerial(t *testing.T) {
	t.Parallel()
	rows := &fakeInvoices{}
	h := invoiceHandler(rows, &leadsFake{})

	_, err := h.Handle(t.Context(), query.ListInvoicesPageQuery{TenantID: recTenant, Scope: leadscope.All(), Filter: query.InvoiceListFilter{Number: "INV/26-27/00047"}})
	require.NoError(t, err)
	require.Equal(t, int64(47), rows.gotQuery.NumberSeq)
	require.Equal(t, "INV/26-27/00047", rows.gotQuery.Number)

	// No serial at the end: no invoice number is written that way.
	calls := rows.listCalls
	page, err := h.Handle(t.Context(), query.ListInvoicesPageQuery{TenantID: recTenant, Scope: leadscope.All(), Filter: query.InvoiceListFilter{Number: "INV/"}})
	require.NoError(t, err)
	require.Empty(t, page.Items)
	require.Equal(t, calls, rows.listCalls)
}

// The single invoice read follows the order's lead scope; an invoice outside it is not found.
func TestGetInvoice_FollowsTheOrdersScope(t *testing.T) {
	t.Parallel()
	orders, orderID := newScopedOrder(t, cnLead)
	leads := &leadsFake{assignee: map[string]string{cnLead: scopeReport}}
	invoices, _ := invoiceWithNotes(t, orderID)
	h := query.NewGetInvoiceHandler(orders, invoices, creditnotetest.NewFakeRepository(), leads)

	v, err := h.Handle(t.Context(), query.GetInvoiceQuery{TenantID: scopeTenant, InvoiceID: cnInvoiceID, Scope: scopeOf(t, leadscope.Input{MembershipID: scopeReport})})
	require.NoError(t, err)
	require.Equal(t, cnInvoiceID, v.ID)
	require.Equal(t, int64(11800), v.GrandTotalPaise)

	_, err = h.Handle(t.Context(), query.GetInvoiceQuery{TenantID: scopeTenant, InvoiceID: cnInvoiceID, Scope: scopeOf(t, leadscope.Input{MembershipID: scopePeer})})
	require.ErrorIs(t, err, query.ErrInvoiceNotFound)

	_, err = h.Handle(t.Context(), query.GetInvoiceQuery{TenantID: scopeTenant, InvoiceID: "0190a000-0000-7000-8000-0000000000f9", Scope: leadscope.All()})
	require.ErrorIs(t, err, query.ErrInvoiceNotFound)
}
