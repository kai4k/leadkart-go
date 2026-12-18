package query_test

import (
	"context"
	"fmt"
	"github.com/google/uuid"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead/crmleadtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

var phoneSeq atomic.Int64

// aLead is a manual lead of the test company with the given name, created at at.
func aLead(t *testing.T, repo *crmleadtest.FakeRepository, name string, at time.Time) *crmlead.CrmLead {
	t.Helper()
	l, err := crmlead.NewManual(crmlead.ID(ids.NewV7().String()), testTenantID,
		crmlead.Profile{ContactName: name, PhoneE164: fmt.Sprintf("+91980000%04d", phoneSeq.Add(1)), Pincode: "411001"}, "", at)
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), l))
	return l
}

// A lead the company has is a LeadView, one it does not is ErrLeadNotFound (never the repository's own error).
func TestGetLead_AViewOrNotFound(t *testing.T) {
	t.Parallel()
	repo := crmleadtest.NewFakeRepository()
	l := aLead(t, repo, "Sharma Medicals", pinnedNow())
	h := query.NewGetLeadHandler(repo)

	v, err := h.Handle(t.Context(), query.GetLeadQuery{TenantID: testTenantID, LeadID: l.ID()})
	require.NoError(t, err)
	require.Equal(t, l.ID().String(), v.ID)

	_, err = h.Handle(t.Context(), query.GetLeadQuery{TenantID: testTenantID, LeadID: leadIDA})
	require.ErrorIs(t, err, query.ErrLeadNotFound)

	_, err = h.Handle(t.Context(), query.GetLeadQuery{LeadID: l.ID()})
	require.Error(t, err)
}

type fixedDay struct{ offset int }

func (d fixedDay) OffsetMinutes(context.Context, tenant.ID) (int, error) { return d.offset, nil }

type fakeTeam struct{ under map[string][]string }

func (f fakeTeam) Subtree(_ context.Context, _ tenancy.ID, member string) ([]hierarchy.Node, error) {
	var out []hierarchy.Node
	for _, id := range f.under[member] {
		out = append(out, hierarchy.Node{ID: id})
	}
	return out, nil
}

func listHandler(repo *crmleadtest.FakeRepository, team query.TeamReader) query.ListLeadsHandler {
	return query.NewListLeadsHandler(repo, team, fixedDay{offset: 330}, pinnedNow)
}

// assignedLead is a lead held by member ("" = the pool).
func assignedLead(t *testing.T, repo *crmleadtest.FakeRepository, name, member string, at time.Time) *crmlead.CrmLead {
	t.Helper()
	l := aLead(t, repo, name, at)
	if member != "" {
		require.NoError(t, repo.UpdateByID(t.Context(), testTenantID, l.ID(), func(cur *crmlead.CrmLead) (bool, error) {
			return true, cur.Assign(member, uuid.NewString(), "test", at)
		}))
	}
	return l
}

func names(p pagination.Page[query.LeadView]) []string {
	out := make([]string, 0, len(p.Items))
	for _, v := range p.Items {
		out = append(out, v.ContactName)
	}
	return out
}

// The list is newest first and paged; a caller scoped to members sees only their leads.
func TestListLeads_PagedAndScoped(t *testing.T) {
	t.Parallel()
	repo := crmleadtest.NewFakeRepository()
	base := pinnedNow()
	aLead(t, repo, "Oldest", base)
	aLead(t, repo, "Middle", base.Add(time.Hour))
	newest := aLead(t, repo, "Newest", base.Add(2*time.Hour))
	h := listHandler(repo, nil)

	first, err := h.Handle(t.Context(), query.ListLeadsQuery{TenantID: testTenantID, PageSize: 2, Scope: leadscope.All()})
	require.NoError(t, err)
	require.True(t, first.HasMore)
	require.Equal(t, newest.ID().String(), first.Items[0].ID)

	member := "01923400-0000-7000-8000-cccccccc00a1"
	scoped, err := h.Handle(t.Context(), query.ListLeadsQuery{TenantID: testTenantID,
		Scope: leadscope.Resolve(leadscope.Input{MembershipID: member}, nil)})
	require.NoError(t, err)
	require.Empty(t, scoped.Items, "no lead is held by that member")
	require.NotNil(t, scoped.Items, "an empty page is [], never null")

	_, err = h.Handle(t.Context(), query.ListLeadsQuery{})
	require.Error(t, err)
}

// `owner` and `team` are a union, narrowed by the scope.
func TestListLeads_TeamAndOwnersAreAUnion(t *testing.T) {
	t.Parallel()
	repo := crmleadtest.NewFakeRepository()
	boss, rep, solo, other := "01923400-0000-7000-8000-cccccccc00b1", "01923400-0000-7000-8000-cccccccc00b2",
		"01923400-0000-7000-8000-cccccccc00b3", "01923400-0000-7000-8000-cccccccc00b4"
	base := pinnedNow()
	assignedLead(t, repo, "Boss lead", boss, base)
	assignedLead(t, repo, "Rep lead", rep, base.Add(time.Hour))
	assignedLead(t, repo, "Solo lead", solo, base.Add(2*time.Hour))
	assignedLead(t, repo, "Other lead", other, base.Add(3*time.Hour))
	h := listHandler(repo, fakeTeam{under: map[string][]string{boss: {boss, rep}}})

	got, err := h.Handle(t.Context(), query.ListLeadsQuery{TenantID: testTenantID, Scope: leadscope.All(),
		Owners: listquery.OwnerQuery{Team: boss, Owners: []string{solo}}})
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"Boss lead", "Rep lead", "Solo lead"}, names(got))
}

// An owner outside the scope is an empty page, not the whole scope and not an error.
func TestListLeads_OwnerOutsideScopeIsAnEmptyPage(t *testing.T) {
	t.Parallel()
	repo := crmleadtest.NewFakeRepository()
	self, other := "01923400-0000-7000-8000-cccccccc00c1", "01923400-0000-7000-8000-cccccccc00c2"
	assignedLead(t, repo, "Mine", self, pinnedNow())
	assignedLead(t, repo, "Theirs", other, pinnedNow())
	h := listHandler(repo, nil)
	scope := leadscope.Resolve(leadscope.Input{MembershipID: self}, nil)

	got, err := h.Handle(t.Context(), query.ListLeadsQuery{TenantID: testTenantID, Scope: scope,
		Owners: listquery.OwnerQuery{Owners: []string{other}}})
	require.NoError(t, err)
	require.Empty(t, got.Items)
	require.NotNil(t, got.Items)

	own, err := h.Handle(t.Context(), query.ListLeadsQuery{TenantID: testTenantID, Scope: scope})
	require.NoError(t, err)
	require.Equal(t, []string{"Mine"}, names(own))
}

// owner=none lists the pool for a reader who sees it, and nothing for one who does not.
func TestListLeads_PoolOnlyForTheUnassignedReader(t *testing.T) {
	t.Parallel()
	repo := crmleadtest.NewFakeRepository()
	self := "01923400-0000-7000-8000-cccccccc00d1"
	assignedLead(t, repo, "Pool lead", "", pinnedNow())
	assignedLead(t, repo, "Mine", self, pinnedNow())
	h := listHandler(repo, nil)
	pool := listquery.OwnerQuery{Unassigned: true}

	reader, err := h.Handle(t.Context(), query.ListLeadsQuery{TenantID: testTenantID, Owners: pool,
		Scope: leadscope.Resolve(leadscope.Input{MembershipID: self, Unassigned: true}, nil)})
	require.NoError(t, err)
	require.Equal(t, []string{"Pool lead"}, names(reader))

	plain, err := h.Handle(t.Context(), query.ListLeadsQuery{TenantID: testTenantID, Owners: pool,
		Scope: leadscope.Resolve(leadscope.Input{MembershipID: self}, nil)})
	require.NoError(t, err)
	require.Empty(t, plain.Items)
}

// A `team` with nobody under them (a stale id, another company's) is an empty page, never the caller's whole scope.
func TestListLeads_ATeamOfNobodyIsAnEmptyPage(t *testing.T) {
	t.Parallel()
	repo := crmleadtest.NewFakeRepository()
	assignedLead(t, repo, "Some lead", "01923400-0000-7000-8000-cccccccc00b1", pinnedNow())
	h := listHandler(repo, fakeTeam{under: map[string][]string{}})

	got, err := h.Handle(t.Context(), query.ListLeadsQuery{TenantID: testTenantID, Scope: leadscope.All(),
		Owners: listquery.OwnerQuery{Team: "01923400-0000-7000-8000-cccccccc00ff"}})
	require.NoError(t, err)
	require.Empty(t, got.Items)
	require.NotNil(t, got.Items, "an empty page is [], never null")
}
