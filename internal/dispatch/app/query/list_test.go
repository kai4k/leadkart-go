package query_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

const (
	meM    = "0190a000-0000-7000-8000-00000000000a"
	peerM  = "0190a000-0000-7000-8000-00000000000c"
	tidT   = tenant.ID("0190a000-0000-7000-8000-0000000000ff")
	leadMe = "0190a000-0000-7000-8000-0000000000a1"
)

type fakeNotes struct {
	rows   []query.ConsignmentNoteView
	err    error
	gotF   query.NoteListFilter
	gotLim int
	called bool
}

func (f *fakeNotes) ListNotes(_ context.Context, _ tenant.ID, flt query.NoteListFilter, _ listquery.Sort, _ pagination.Cursor, limit int) (query.NoteScan, error) {
	f.called, f.gotF, f.gotLim = true, flt, limit
	return query.NoteScan{Rows: f.rows}, f.err
}

type leadsOf struct{ assignee map[string]string }

func (l leadsOf) LeadIDsAssignedTo(_ context.Context, _ tenancy.ID, members []string) ([]string, error) {
	var out []string
	for lead, a := range l.assignee {
		if slices.Contains(members, a) {
			out = append(out, lead)
		}
	}
	return out, nil
}

func (l leadsOf) AssigneeOf(_ context.Context, _ tenancy.ID, lead string) (string, bool, error) {
	a, ok := l.assignee[lead]
	return a, ok, nil
}

func notes(n int) []query.ConsignmentNoteView {
	base := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	out := make([]query.ConsignmentNoteView, n)
	for i := range out {
		out[i] = query.ConsignmentNoteView{ID: fmt.Sprintf("n-%d", i), OrderID: fmt.Sprintf("o-%d", i), CreatedAt: base.Add(-time.Duration(i) * time.Hour)}
	}
	return out
}

func scope(t *testing.T, in leadscope.Input) leadscope.Scope {
	t.Helper()
	s := leadscope.Resolve(in, nil)
	return s
}

// C-3: the list of consignment notes follows the orders' lead scope. A whole-company reader (dispatch)
// lists everything with no filter; a restricted reader binds the lead ids of their scope (the note keeps
// its order's lead, RG2-I2), never the orders of those leads.
func TestListConsignmentNotes_ScopeBindsTheVisibleLeads(t *testing.T) {
	t.Parallel()
	leads := leadsOf{assignee: map[string]string{leadMe: meM, "lead-peer": peerM}}
	for name, tc := range map[string]struct {
		scope        leadscope.Scope
		wantRestrict bool
		wantLeads    []string
	}{
		"all":  {scope(t, leadscope.Input{MembershipID: meM, All: true}), false, nil},
		"own":  {scope(t, leadscope.Input{MembershipID: meM}), true, []string{leadMe}},
		"zero": {leadscope.Scope{}, true, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := &fakeNotes{rows: notes(1)}
			_, err := newList(r, leads).Handle(t.Context(), query.ListConsignmentNotesPageQuery{TenantID: tidT, Scope: tc.scope, Statuses: []string{"in_transit"}})
			require.NoError(t, err)
			if tc.wantLeads == nil && tc.wantRestrict {
				require.False(t, r.called, "a scope that sees no lead reads nothing")
				return
			}
			require.Equal(t, tc.wantRestrict, r.gotF.Leads.Restricted)
			require.Equal(t, tc.wantLeads, r.gotF.Leads.IDs)
			require.Equal(t, []string{"in_transit"}, r.gotF.Statuses)
		})
	}
}

func TestListConsignmentNotes_PeeksOneExtraRowAndBuildsTheCursor(t *testing.T) {
	t.Parallel()
	r := &fakeNotes{rows: notes(3)}
	page, err := newList(r, leadsOf{}).
		Handle(t.Context(), query.ListConsignmentNotesPageQuery{TenantID: tidT, PageSize: 2, Scope: leadscope.All()})
	require.NoError(t, err)
	require.Equal(t, 3, r.gotLim)
	require.Len(t, page.Items, 2)
	require.True(t, page.HasMore)
	require.NotEmpty(t, page.NextCursor)
}

func TestListConsignmentNotes_ReaderFailureFails(t *testing.T) {
	t.Parallel()
	boom := errors.New("db down")
	_, err := newList(&fakeNotes{err: boom}, leadsOf{}).
		Handle(t.Context(), query.ListConsignmentNotesPageQuery{TenantID: tidT, Scope: leadscope.All()})
	require.ErrorIs(t, err, boom)
}

type teamOf []string

func (m teamOf) Subtree(context.Context, tenancy.ID, string) ([]hierarchy.Node, error) {
	out := make([]hierarchy.Node, 0, len(m))
	for _, id := range m {
		out = append(out, hierarchy.Node{ID: id})
	}
	return out, nil
}

// customersNamed answers a name search with its ids, remembering the members it was bound to.
type customersNamed struct {
	ids       []string
	assignees []string
}

func (c *customersNamed) SearchByName(context.Context, tenancy.ID, string, int) ([]string, error) {
	return c.ids, nil
}

func (c *customersNamed) SearchByNameAssignedTo(_ context.Context, _ tenancy.ID, _ string, assignees []string, _ int) ([]string, error) {
	c.assignees = assignees
	return c.ids, nil
}

type istDay struct{}

func (istDay) OffsetMinutes(context.Context, tenant.ID) (int, error) { return 330, nil }

func newList(r query.NoteReader, leads query.LeadSource) query.ListConsignmentNotesPageHandler {
	return newListWith(r, leads, teamOf{}, &customersNamed{})
}

func newListWith(r query.NoteReader, leads query.LeadSource, team query.TeamReader, c query.CustomerSearch) query.ListConsignmentNotesPageHandler {
	return query.NewListConsignmentNotesPageHandler(r, leads, team, c, istDay{})
}

func TestListConsignmentNotes_OwnerAndTeamNarrowTheScope(t *testing.T) {
	t.Parallel()
	leads := leadsOf{assignee: map[string]string{leadMe: meM, "lead-peer": peerM}}
	for name, tc := range map[string]struct {
		owners listquery.OwnerQuery
		team   teamOf
		scope  leadscope.Scope
		want   []string // nil: nothing is read
	}{
		"an owner, whole company":    {listquery.OwnerQuery{Owners: []string{peerM}}, nil, leadscope.All(), []string{"lead-peer"}},
		"a team, whole company":      {listquery.OwnerQuery{Team: meM}, teamOf{meM}, leadscope.All(), []string{leadMe}},
		"an owner outside the scope": {listquery.OwnerQuery{Owners: []string{peerM}}, nil, scope(t, leadscope.Input{MembershipID: meM}), nil},
		"a team of nobody is nobody": {listquery.OwnerQuery{Team: peerM}, teamOf{}, leadscope.All(), nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := &fakeNotes{}
			_, err := newListWith(r, leads, tc.team, &customersNamed{}).Handle(t.Context(),
				query.ListConsignmentNotesPageQuery{TenantID: tidT, Scope: tc.scope, Owners: tc.owners})
			require.NoError(t, err)
			require.Equal(t, tc.want != nil, r.called)
			require.Equal(t, tc.want, r.gotF.Leads.IDs)
		})
	}
}

func TestListConsignmentNotes_CustomerSearch(t *testing.T) {
	t.Parallel()
	q := query.ListConsignmentNotesPageQuery{TenantID: tidT, Scope: scope(t, leadscope.Input{MembershipID: meM}), Customer: "asha"}

	r, found := &fakeNotes{}, &customersNamed{ids: []string{leadMe}}
	_, err := newListWith(r, leadsOf{}, teamOf{}, found).Handle(t.Context(), q)
	require.NoError(t, err)
	require.Equal(t, []string{meM}, found.assignees, "a restricted reader searches only their own customers")
	require.Equal(t, []string{leadMe}, r.gotF.Leads.IDs)

	r = &fakeNotes{}
	_, err = newListWith(r, leadsOf{}, teamOf{}, &customersNamed{}).Handle(t.Context(), q)
	require.NoError(t, err)
	require.False(t, r.called, "no customer of that name reads nothing")

	wide := &customersNamed{ids: make([]string, query.MaxCustomerMatches+1)}
	_, err = newListWith(&fakeNotes{}, leadsOf{}, teamOf{}, wide).Handle(t.Context(), q)
	require.ErrorIs(t, err, query.ErrCustomerSearchTooBroad)
}

func TestListConsignmentNotes_DaysAreTheCompanysBusinessDays(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	r := &fakeNotes{}
	_, err := newList(r, leadsOf{}).Handle(t.Context(), query.ListConsignmentNotesPageQuery{
		TenantID: tidT, Scope: leadscope.All(), Created: listquery.DateRange{From: &day, To: &day},
	})
	require.NoError(t, err)
	require.Equal(t, time.Date(2026, 11, 19, 18, 30, 0, 0, time.UTC), r.gotF.CreatedFrom.UTC())
	require.Equal(t, time.Date(2026, 11, 20, 18, 30, 0, 0, time.UTC), r.gotF.CreatedBefore.UTC(), "the whole of the last day")
	require.Nil(t, r.gotF.DispatchedFrom)
}

// The next page resumes after the last row's value of the sort's own column; a row with none says so.
func TestListConsignmentNotes_CursorCarriesTheSortsValue(t *testing.T) {
	t.Parallel()
	created := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	sent, due := created.Add(time.Hour), created.Add(2*time.Hour)
	full := query.ConsignmentNoteView{ID: "n1", CreatedAt: created, DispatchedAt: &sent, ExpectedDeliveryAt: &due}
	bare := query.ConsignmentNoteView{ID: "n2", CreatedAt: created}
	for name, tc := range map[string]struct {
		sort listquery.Sort
		row  query.ConsignmentNoteView
		want pagination.Cursor
	}{
		"created":            {listquery.Sort{Key: "created", Dir: listquery.Desc}, full, pagination.Cursor{Key: "created:desc", ID: "n1", SortValue: created}},
		"dispatched":         {listquery.Sort{Key: "dispatched", Dir: listquery.Desc}, full, pagination.Cursor{Key: "dispatched:desc", ID: "n1", SortValue: sent}},
		"not yet dispatched": {listquery.Sort{Key: "dispatched", Dir: listquery.Desc}, bare, pagination.Cursor{Key: "dispatched:desc", ID: "n2", Null: true}},
		"expected":           {listquery.Sort{Key: "expected_delivery", Dir: listquery.Asc}, full, pagination.Cursor{Key: "expected_delivery:asc", ID: "n1", SortValue: due}},
		"no expected date":   {listquery.Sort{Key: "expected_delivery", Dir: listquery.Asc}, bare, pagination.Cursor{Key: "expected_delivery:asc", ID: "n2", Null: true}},
	} {
		assert.Equal(t, tc.want, query.NoteKeyOf(tc.row, tc.sort).Cursor(tc.sort), name)
	}
}
