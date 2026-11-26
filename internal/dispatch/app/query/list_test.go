package query_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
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

func (f *fakeNotes) ListNotes(_ context.Context, _ tenant.ID, flt query.NoteListFilter, _ pagination.Cursor, limit int) ([]query.ConsignmentNoteView, error) {
	f.called, f.gotF, f.gotLim = true, flt, limit
	return f.rows, f.err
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

type ordersOfLeads struct {
	byLead map[string][]string
	asked  []string
}

func (o *ordersOfLeads) OrderIDsOfLeads(_ context.Context, _ tenancy.ID, leads []string) ([]string, error) {
	o.asked = leads
	var out []string
	for _, l := range leads {
		out = append(out, o.byLead[l]...)
	}
	return out, nil
}

type noTeam struct{}

func (noTeam) Subtree(context.Context, tenancy.ID, string) ([]hierarchy.Node, error) { return nil, nil }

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
	s, err := leadscope.Resolve(t.Context(), noTeam{}, tenancy.ID(tidT), in)
	require.NoError(t, err)
	return s
}

// C-3: the list of consignment notes follows the orders' lead scope. A whole-company reader (dispatch)
// lists everything with no filter; a restricted reader lists the notes of the orders of their own leads.
func TestListConsignmentNotes_ScopeNarrowsToTheOrdersOfVisibleLeads(t *testing.T) {
	t.Parallel()
	leads := leadsOf{assignee: map[string]string{leadMe: meM, "lead-peer": peerM}}
	orders := &ordersOfLeads{byLead: map[string][]string{leadMe: {"o-1", "o-2"}, "lead-peer": {"o-9"}}}
	for name, tc := range map[string]struct {
		scope        leadscope.Scope
		wantRestrict bool
		wantOrders   []string
	}{
		"all":  {scope(t, leadscope.Input{MembershipID: meM, All: true}), false, nil},
		"own":  {scope(t, leadscope.Input{MembershipID: meM}), true, []string{"o-1", "o-2"}},
		"zero": {leadscope.Scope{}, true, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := &fakeNotes{rows: notes(1)}
			_, err := query.NewListConsignmentNotesPageHandler(r, leads, orders).Handle(t.Context(), query.ListConsignmentNotesPageQuery{TenantID: tidT, Scope: tc.scope, Status: "in_transit"})
			require.NoError(t, err)
			if tc.wantOrders == nil && tc.wantRestrict {
				require.False(t, r.called, "a scope that sees no order reads nothing")
				return
			}
			require.Equal(t, tc.wantRestrict, r.gotF.RestrictToOrders)
			require.Equal(t, tc.wantOrders, r.gotF.OrderIDs)
			require.Equal(t, "in_transit", r.gotF.Status)
		})
	}
}

func TestListConsignmentNotes_PeeksOneExtraRowAndBuildsTheCursor(t *testing.T) {
	t.Parallel()
	r := &fakeNotes{rows: notes(3)}
	page, err := query.NewListConsignmentNotesPageHandler(r, leadsOf{}, &ordersOfLeads{}).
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
	_, err := query.NewListConsignmentNotesPageHandler(&fakeNotes{err: boom}, leadsOf{}, &ordersOfLeads{}).
		Handle(t.Context(), query.ListConsignmentNotesPageQuery{TenantID: tidT, Scope: leadscope.All()})
	require.ErrorIs(t, err, boom)
}
