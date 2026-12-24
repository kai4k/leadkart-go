package query_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval/approvaltest"
)

// directoryFake is a LeadDirectory over lead id -> contact that counts its calls. searchHits
// are the company's leads whose name matches; assigneeOf says whose each one is, for the scoped search.
type directoryFake struct {
	contacts      map[string]leadcontact.Contact
	contactsCalls int
	askedIDs      []string
	searchCalls   int
	searchLimit   int
	searchHits    []string
	assigneeOf    map[string]string
	scopedCalls   int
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

// SearchByNameAssignedTo answers only the matches assigned to one of assignees, at most limit of them,
// as the scoped statement does: matches outside the scope are never counted.
func (d *directoryFake) SearchByNameAssignedTo(_ context.Context, _ tenancy.ID, _ string, assignees []string, limit int) ([]string, error) {
	d.searchCalls++
	d.scopedCalls++
	d.searchLimit = limit
	out := []string{}
	for _, id := range d.searchHits {
		if slices.Contains(assignees, d.assigneeOf[id]) && len(out) < limit {
			out = append(out, id)
		}
	}
	return out, d.err
}

func (d *directoryFake) SearchByPhone(ctx context.Context, t tenancy.ID, q string, limit int) ([]string, error) {
	return d.SearchByName(ctx, t, q, limit)
}

func (d *directoryFake) SearchByPhoneAssignedTo(ctx context.Context, t tenancy.ID, q string, assignees []string, limit int) ([]string, error) {
	return d.SearchByNameAssignedTo(ctx, t, q, assignees, limit)
}

func (d *directoryFake) SearchByGSTIN(ctx context.Context, t tenancy.ID, q string, limit int) ([]string, error) {
	return d.SearchByName(ctx, t, q, limit)
}

func (d *directoryFake) SearchByGSTINAssignedTo(ctx context.Context, t tenancy.ID, q string, assignees []string, limit int) ([]string, error) {
	return d.SearchByNameAssignedTo(ctx, t, q, assignees, limit)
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
			dir := &directoryFake{searchHits: tc.hits, assigneeOf: leads.assignee}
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

// RG2-I1: a restricted caller's search runs inside their scope, so the cap counts only the leads they
// may see. A company with 2,500 "Sha..." leads, three of them the rep's, answers the rep's three; the
// refusal (which would tell them how many leads OUTSIDE their scope share the prefix) never happens.
func TestCustomerSearch_RestrictedScopeCountsOnlyItsOwnMatches(t *testing.T) {
	t.Parallel()
	hits := make([]string, 0, 2500)
	assignee := map[string]string{}
	for i := range 2500 {
		id := fmt.Sprintf("l-%04d", i)
		hits = append(hits, id)
		assignee[id] = scopePeer
	}
	for _, id := range []string{"l-0007", "l-1200", "l-2499"} {
		assignee[id] = scopeMe
	}
	for name, run := range map[string]func(dir *directoryFake, scope leadscope.Scope) (any, []string, error){
		"orders": func(dir *directoryFake, scope leadscope.Scope) (any, []string, error) {
			r := &fakeOrderReader{rows: orderViews(1)}
			page, err := query.NewListOrdersPageHandler(r, &leadsFake{assignee: assignee}, query.WithCustomers(dir)).Handle(t.Context(),
				query.ListOrdersPageQuery{TenantID: scopeTenant, Scope: scope, Filter: query.OrderListFilter{Customer: "sha"}})
			return page, r.gotF.LeadIDs, err
		},
		"quotations": func(dir *directoryFake, scope leadscope.Scope) (any, []string, error) {
			r := &fakeQuotationReader{rows: []query.QuotationView{{ID: "q1"}}}
			page, err := query.NewListQuotationsPageHandler(r, &leadsFake{assignee: assignee}, query.WithCustomers(dir)).Handle(t.Context(),
				query.ListQuotationsPageQuery{TenantID: scopeTenant, Scope: scope, Filter: query.QuotationListFilter{Customer: "sha"}})
			return page, r.gotF.LeadIDs, err
		},
	} {
		t.Run(name+" own scope is answered", func(t *testing.T) {
			t.Parallel()
			dir := &directoryFake{searchHits: hits, assigneeOf: assignee}
			_, bound, err := run(dir, scopeOf(t, leadscope.Input{MembershipID: scopeMe}))
			require.NoError(t, err)
			require.Equal(t, 1, dir.scopedCalls, "the search ran inside the scope")
			got := slices.Clone(bound)
			slices.Sort(got)
			require.Equal(t, []string{"l-0007", "l-1200", "l-2499"}, got)
		})
		t.Run(name+" the whole company is still refused", func(t *testing.T) {
			t.Parallel()
			dir := &directoryFake{searchHits: hits, assigneeOf: assignee}
			_, _, err := run(dir, leadscope.All())
			require.ErrorIs(t, err, query.ErrCustomerSearchTooBroad)
			require.Zero(t, dir.scopedCalls)
		})
	}
}

func TestListOrders_NoCustomerSearchNeverTouchesTheDirectorySearch(t *testing.T) {
	t.Parallel()
	dir := &directoryFake{}
	_, err := query.NewListOrdersPageHandler(&fakeOrderReader{rows: orderViews(1)}, noLeads, query.WithCustomers(dir)).
		Handle(t.Context(), query.ListOrdersPageQuery{TenantID: "t1", Scope: leadscope.All()})
	require.NoError(t, err)
	require.Zero(t, dir.searchCalls)
}

type noTeam struct{}

func (noTeam) Subtree(_ context.Context, _ tenancy.ID, m string) ([]hierarchy.Node, error) {
	return []hierarchy.Node{{ID: m}}, nil
}

type initialPolicy struct{}

func (initialPolicy) ReadPolicy(context.Context, tenancy.ID) (commercepolicy.Versioned, error) {
	return commercepolicy.Initial(), nil
}

// countingNames names every member and records how many it was asked for.
type countingNames struct{ asked *[]int }

func (c countingNames) MemberNames(_ context.Context, _ tenancy.ID, ids []string) (map[string]string, error) {
	*c.asked = append(*c.asked, len(ids))
	out := make(map[string]string, len(ids))
	for _, id := range ids {
		out[id] = "name of " + id
	}
	return out, nil
}

// TestOldestDecidable_CountsTheWindowNamesOnlyWhatTheHomeShows (APR-I6): 40 discount and 30
// write-off requests wait; the window counts each kind up to 25 (a floor at it), the Home shows the
// two longest-waiting across both, and each kind's own oldest for "Today": names are read for those
// rows only (at most rows + one per kind), never for the whole window.
func TestOldestDecidable_CountsTheWindowNamesOnlyWhatTheHomeShows(t *testing.T) {
	t.Parallel()
	tid := tenancy.ID("0197a2c0-0000-7000-8000-0000000000aa")
	repo := approvaltest.NewFakeRepository()
	start := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	add := func(i int, kind approval.Kind) {
		in := approval.NewInput{
			ID: approval.ID(fmt.Sprintf("r-%03d", i)), TenantID: tid, Kind: kind,
			RequestedValue: 800, LimitAtRequest: 500,
			Requester: memberid.ID(fmt.Sprintf("m-%03d", i)), RequesterRank: 50,
			Reason: "matching the distributor's rate", Now: start.Add(time.Duration(i) * time.Minute),
		}
		if kind == approval.KindDiscount {
			in.Subject = approval.Subject{QuotationID: fmt.Sprintf("q-%03d", i), RevisionNumber: 1, Ref: "QT-0001", CustomerLeadID: "lead"}
		} else {
			in.Subject = approval.Subject{OrderID: "o", InvoiceID: fmt.Sprintf("i-%03d", i), Ref: "SO-0001", CustomerLeadID: "lead"}
			in.RequestedValue, in.LimitAtRequest = 4500, 0
		}
		r, err := approval.New(in)
		require.NoError(t, err)
		require.NoError(t, repo.Add(t.Context(), r))
	}
	// write-offs wait longest (minutes 0..29), then the discounts (minutes 30..69)
	for i := range 30 {
		add(i, approval.KindWriteOff)
	}
	for i := 30; i < 70; i++ {
		add(i, approval.KindDiscount)
	}
	var asked []int
	reads := query.NewApprovalReads(repo, noTeam{}, initialPolicy{}, countingNames{asked: &asked})
	ten := 10
	admin := approval.Caller{MembershipID: "admin", Rank: &ten, MayApprove: func(approval.Kind) bool { return true }}

	got, err := query.NewOldestDecidableApprovalsHandler(reads).Handle(t.Context(), query.OldestDecidableQuery{
		TenantID: tid, Caller: admin, Window: 25, Rows: 2,
	})
	require.NoError(t, err)
	require.EqualValues(t, 50, got.Count, "25 of each kind read")
	require.True(t, got.Capped)
	require.Len(t, got.Oldest, 2)
	require.Equal(t, []string{"r-000", "r-001"}, []string{got.Oldest[0].ID, got.Oldest[1].ID}, "the longest-waiting across both kinds")
	require.Equal(t, "name of m-000", got.Oldest[0].RequesterName)
	require.Equal(t, "r-030", got.PerKind[approval.KindDiscount].Oldest.ID, "the discounts' own oldest, for Today")
	require.Equal(t, "name of m-030", got.PerKind[approval.KindDiscount].Oldest.RequesterName)
	require.Equal(t, "r-000", got.PerKind[approval.KindWriteOff].Oldest.ID)
	require.EqualValues(t, 25, got.PerKind[approval.KindWriteOff].Count)
	require.Equal(t, []int{3}, asked, "one name read, for the rows shown and each kind's oldest only")
}
