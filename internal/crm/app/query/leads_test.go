package query_test

import (
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead/crmleadtest"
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

// The list is newest first and paged; a caller scoped to members sees only their leads, and the unassigned
// pool outside that scope finds nothing rather than someone else's leads.
func TestListLeads_PagedScopedAndPoolOutsideTheScopeIsEmpty(t *testing.T) {
	t.Parallel()
	repo := crmleadtest.NewFakeRepository()
	base := pinnedNow()
	aLead(t, repo, "Oldest", base)
	aLead(t, repo, "Middle", base.Add(time.Hour))
	newest := aLead(t, repo, "Newest", base.Add(2*time.Hour))
	h := query.NewListLeadsHandler(repo)

	first, err := h.Handle(t.Context(), query.ListLeadsQuery{TenantID: testTenantID, PageSize: 2})
	require.NoError(t, err)
	require.True(t, first.HasMore)
	require.Equal(t, []string{newest.ID().String(), first.Items[1].ID}, []string{first.Items[0].ID, first.Items[1].ID})

	scoped, err := h.Handle(t.Context(), query.ListLeadsQuery{TenantID: testTenantID, SelfFilter: []string{"01923400-0000-7000-8000-cccccccc00a1"}})
	require.NoError(t, err)
	require.Empty(t, scoped.Items, "no lead is held by that member")

	pool, err := h.Handle(t.Context(), query.ListLeadsQuery{TenantID: testTenantID,
		Filter: crmlead.ListFilter{UnassignedOnly: true}, SelfFilter: []string{"01923400-0000-7000-8000-cccccccc00a1"}})
	require.NoError(t, err)
	require.Empty(t, pool.Items)
	require.NotNil(t, pool.Items, "an empty page is [], never null")

	_, err = h.Handle(t.Context(), query.ListLeadsQuery{})
	require.Error(t, err)
}
