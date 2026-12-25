//go:build integration

// arch-test:no-timeout-needed — per-test clone database; each case is a few short tenant-scoped txs.

package adapters_test

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// Each filter of the invoices list answers its own invoices, a page at a time, within the leads asked for and the
// company; the count is over the same rows.
//
// SQL-contract: list filters, keyset page, scope predicate and tenant RLS
func TestInvoiceListReader_FiltersPagesScopeAndTenant(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	_, owing := b.invoicedWithAppliedToken(5_000)
	_, paid := b.invoicedWithAppliedToken(owing.GrandTotalPaise())
	cancelledOrder, cancelled := b.invoicedWithAppliedToken(5_000)
	require.NoError(t, b.cancelOrder(b.tx, cancelledOrder, order.MoneyKeepAsAdvance, nil))
	b.settle(b.cancelledStep(cancelledOrder))

	owingLead, paidLead, cancelledLead := owing.Buyer().LeadID, paid.Buyer().LeadID, cancelled.Buyer().LeadID
	a, p, c := owing.ID().String(), paid.ID().String(), cancelled.ID().String()
	reader := adapters.NewInvoiceListReader(b.pool, b.tx)
	today, later := nowUTC(), nowUTC().AddDate(1, 0, 0)
	hourAgo, hourOn := today.Add(-time.Hour), today.Add(time.Hour)

	walk := func(tid tenancy.ID, q query.InvoiceReadQuery, dir listquery.Dir) []string {
		t.Helper()
		if q.Today.IsZero() {
			q.Today = today
		}
		q.Sort = listquery.Sort{Key: query.InvoiceSortIssued, Dir: dir}
		ids, cursor := []string{}, pagination.Cursor{}
		for range 5 {
			rows, err := reader.ListInvoices(b.ctx, tid, q, cursor, 1)
			require.NoError(t, err)
			if len(rows) == 0 {
				break
			}
			ids = append(ids, rows[0].ID)
			cursor = pagination.Cursor{SortValue: rows[0].IssuedAt, ID: rows[0].ID}
		}
		n, err := reader.CountInvoices(b.ctx, tid, q, 10)
		require.NoError(t, err)
		require.Len(t, ids, n, "%+v", q)
		return ids
	}

	for name, tc := range map[string]struct {
		q    query.InvoiceReadQuery
		want []string
	}{
		"all":                 {query.InvoiceReadQuery{}, []string{a, p, c}},
		"open":                {query.InvoiceReadQuery{Status: query.InvoiceOpen}, []string{a}},
		"nothing open later":  {query.InvoiceReadQuery{Status: query.InvoiceOpen, Today: later}, []string{}},
		"overdue":             {query.InvoiceReadQuery{Status: query.InvoiceOverdue, Today: later}, []string{a}},
		"paid":                {query.InvoiceReadQuery{Status: query.InvoicePaid}, []string{p}},
		"cancelled":           {query.InvoiceReadQuery{Status: query.InvoiceCancelled}, []string{c}},
		"number":              {query.InvoiceReadQuery{Number: paid.Number().String()}, []string{p}},
		"unknown number":      {query.InvoiceReadQuery{Number: "999999"}, []string{}},
		"customer":            {query.InvoiceReadQuery{CustomerLeadID: paidLead}, []string{p}},
		"status and customer": {query.InvoiceReadQuery{Status: query.InvoicePaid, CustomerLeadID: owingLead}, []string{}},
		"issued in range":     {query.InvoiceReadQuery{IssuedFrom: &hourAgo, IssuedTo: &hourOn}, []string{a, p, c}},
		"issued later":        {query.InvoiceReadQuery{IssuedFrom: &hourOn}, []string{}},
		"own leads":           {query.InvoiceReadQuery{RestrictToLeads: true, LeadIDs: []string{owingLead, cancelledLead}}, []string{a, c}},
		"own leads cancelled": {query.InvoiceReadQuery{Status: query.InvoiceCancelled, RestrictToLeads: true, LeadIDs: []string{owingLead}}, []string{}},
		"no leads":            {query.InvoiceReadQuery{RestrictToLeads: true}, []string{}},
	} {
		up := walk(b.tid, tc.q, listquery.Asc)
		require.ElementsMatch(t, tc.want, up, name)
		slices.Reverse(up)
		require.Equal(t, up, walk(b.tid, tc.q, listquery.Desc), name)
	}

	other := tenancy.ID(uuid.NewString())
	for _, status := range []query.InvoiceStatus{"", query.InvoiceOpen, query.InvoiceCancelled} {
		require.Empty(t, walk(other, query.InvoiceReadQuery{Status: status}, listquery.Desc), "another company's %q", status)
	}
}
