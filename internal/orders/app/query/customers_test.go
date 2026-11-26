package query_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// directoryFake is a leadcontact.Directory over lead id -> contact that counts its calls.
type directoryFake struct {
	contacts      map[string]leadcontact.Contact
	contactsCalls int
	askedIDs      []string
	searchCalls   int
	searchLimit   int
	searchHits    []string
	err           error
}

func (d *directoryFake) Contacts(_ context.Context, _ tenancy.ID, ids []string) (map[string]leadcontact.Contact, error) {
	d.contactsCalls++
	d.askedIDs = ids
	out := map[string]leadcontact.Contact{}
	for _, id := range ids {
		if c, ok := d.contacts[id]; ok {
			out[id] = c
		}
	}
	return out, d.err
}

func (d *directoryFake) SearchByName(_ context.Context, _ tenancy.ID, _ string, limit int) ([]string, error) {
	d.searchCalls++
	d.searchLimit = limit
	return d.searchHits, d.err
}

// LB-7: a page names its customers with ONE directory read, whatever the number of rows and however many
// of them share a customer.
func TestListOrders_NamesCustomersInOneRead(t *testing.T) {
	t.Parallel()
	dir := &directoryFake{contacts: map[string]leadcontact.Contact{
		"lead-a": {Name: "Gupta Medical", PhoneE164: "+919800000001"},
		"lead-b": {Name: "Sai Chemist", PhoneE164: "+919800000002"},
	}}
	rows := orderViews(4)
	rows[0].CustomerLeadID, rows[1].CustomerLeadID, rows[2].CustomerLeadID, rows[3].CustomerLeadID = "lead-a", "lead-b", "lead-a", "lead-gone"
	h := query.NewListOrdersPageHandler(&fakeOrderReader{rows: rows}, noLeads, query.WithCustomers(dir))
	page, err := h.Handle(t.Context(), query.ListOrdersPageQuery{TenantID: "t1", PageSize: 10, Scope: leadscope.All()})
	require.NoError(t, err)
	require.Equal(t, 1, dir.contactsCalls, "one batched read, not one per row")
	require.Equal(t, []string{"lead-a", "lead-b", "lead-gone"}, dir.askedIDs, "each distinct lead asked once")
	require.Equal(t, "Gupta Medical", page.Items[0].CustomerName)
	require.Equal(t, "+919800000002", page.Items[1].CustomerPhoneE164)
	require.Equal(t, "Gupta Medical", page.Items[2].CustomerName)
	require.Empty(t, page.Items[3].CustomerName, "a lead the directory does not know leaves the name empty, not an error")
}

func TestListQuotations_NamesCustomersAndNumbers(t *testing.T) {
	t.Parallel()
	dir := &directoryFake{contacts: map[string]leadcontact.Contact{"lead-a": {Name: "Gupta Medical"}}}
	r := &fakeQuotationReader{rows: []query.QuotationView{{ID: "q1", CustomerLeadID: "lead-a"}}}
	page, err := query.NewListQuotationsPageHandler(r, noLeads, query.WithCustomers(dir)).
		Handle(t.Context(), query.ListQuotationsPageQuery{TenantID: "t1", Scope: leadscope.All()})
	require.NoError(t, err)
	require.Equal(t, "Gupta Medical", page.Items[0].CustomerName)
}

func TestListOrders_DirectoryFailureFailsTheRead(t *testing.T) {
	t.Parallel()
	boom := errors.New("crm down")
	dir := &directoryFake{err: boom}
	rows := orderViews(1)
	rows[0].CustomerLeadID = "lead-a"
	_, err := query.NewListOrdersPageHandler(&fakeOrderReader{rows: rows}, noLeads, query.WithCustomers(dir)).
		Handle(t.Context(), query.ListOrdersPageQuery{TenantID: "t1", Scope: leadscope.All()})
	require.ErrorIs(t, err, boom)
}

// LB-10: the customer search narrows the scope's leads to the ones whose name matches, never widens it.
func TestListOrders_CustomerSearchIntersectsTheScope(t *testing.T) {
	t.Parallel()
	leads := &leadsFake{assignee: map[string]string{"l-me": scopeMe, "l-report": scopeReport, "l-peer": scopePeer}}
	for name, tc := range map[string]struct {
		scope     leadscope.Scope
		hits      []string
		wantLeads []string
		wantRead  bool
	}{
		// the peer's lead matches the name but is outside a team scope
		"team scope":               {scopeOf(t, leadscope.Input{MembershipID: scopeMe, Team: true}), []string{"l-report", "l-peer"}, []string{"l-report"}, true},
		"all scope":                {scopeOf(t, leadscope.Input{MembershipID: scopeMe, All: true}), []string{"l-peer"}, []string{"l-peer"}, true},
		"nothing in scope matches": {scopeOf(t, leadscope.Input{MembershipID: scopeMe}), []string{"l-peer"}, nil, false},
		"nothing matches":          {scopeOf(t, leadscope.Input{MembershipID: scopeMe, All: true}), nil, nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := &directoryFake{searchHits: tc.hits}
			r := &fakeOrderReader{rows: orderViews(1)}
			page, err := query.NewListOrdersPageHandler(r, leads, query.WithCustomers(dir)).Handle(t.Context(),
				query.ListOrdersPageQuery{TenantID: scopeTenant, Scope: tc.scope, Filter: query.OrderListFilter{Customer: "gup"}})
			require.NoError(t, err)
			require.Equal(t, 1, dir.searchCalls)
			if !tc.wantRead {
				require.Zero(t, r.gotLim, "no lead to list: the reader must not run")
				require.Empty(t, page.Items)
				return
			}
			require.True(t, r.gotF.RestrictToLeads)
			got := slices.Clone(r.gotF.LeadIDs)
			slices.Sort(got)
			require.Equal(t, tc.wantLeads, got)
		})
	}
}

// A search that matches more leads than a list can bind is refused, never silently cut.
func TestListQuotations_CustomerSearchTooBroadIsRefused(t *testing.T) {
	t.Parallel()
	hits := make([]string, 2001)
	for i := range hits {
		hits[i] = "lead"
	}
	dir := &directoryFake{searchHits: hits}
	_, err := query.NewListQuotationsPageHandler(&fakeQuotationReader{}, noLeads, query.WithCustomers(dir)).Handle(t.Context(),
		query.ListQuotationsPageQuery{TenantID: "t1", Scope: leadscope.All(), Filter: query.QuotationListFilter{Customer: "a"}})
	require.ErrorIs(t, err, query.ErrCustomerSearchTooBroad)
	require.Equal(t, 2001, dir.searchLimit, "asks for one more than it accepts")
}

func TestListOrders_NoCustomerSearchNeverTouchesTheDirectorySearch(t *testing.T) {
	t.Parallel()
	dir := &directoryFake{}
	_, err := query.NewListOrdersPageHandler(&fakeOrderReader{rows: orderViews(1)}, noLeads, query.WithCustomers(dir)).
		Handle(t.Context(), query.ListOrdersPageQuery{TenantID: "t1", Scope: leadscope.All()})
	require.NoError(t, err)
	require.Zero(t, dir.searchCalls)
}
