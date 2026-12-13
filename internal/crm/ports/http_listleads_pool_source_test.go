// http_listleads_pool_source_test.go — LB-1 (the unassigned pool as a list filter) and LB-2 (where a
// lead came from) at the list handler: what reaches the repository and what the caller is told.

package ports

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
)

// poolClaims is a caller holding only the named crm.leads permissions.
func poolClaims(perms ...string) *jwt.Claims {
	return &jwt.Claims{MembershipID: uuid.NewString(), TenantID: uuid.NewString(), TenantSlug: "acme", Permissions: perms}
}

func listLeadsWith(t *testing.T, claims *jwt.Claims, rawQuery string) (*httptest.ResponseRecorder, *recordingLeadsRepo) {
	t.Helper()
	repo := &recordingLeadsRepo{}
	req := httptest.NewRequestWithContext(h8Ctx(t.Context(), claims), http.MethodGet, "/api/v1/crm/leads?"+rawQuery, nil)
	rec := httptest.NewRecorder()
	handleListLeads(silentLog(), newH8App(repo)).ServeHTTP(rec, req)
	return rec, repo
}

func TestListLeads_UnassignedPool(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions.Crm.Leads
	cases := []struct {
		name      string
		perms     []string
		query     string
		status    int
		code      string
		wantCalls int
		wantPool  bool
	}{
		{name: "the pool holder lists the pool", perms: []string{p.ReadUnassigned}, query: "unassigned=true", status: 200, wantCalls: 1, wantPool: true},
		{name: "an all-scope reader lists the pool", perms: []string{p.ReadAll}, query: "unassigned=true", status: 200, wantCalls: 1, wantPool: true},
		{name: "without the pool permission the filter finds nothing and reads nothing", perms: nil, query: "unassigned=true", status: 200, wantCalls: 0},
		{name: "unassigned=false is no filter", perms: []string{p.ReadAll}, query: "unassigned=false", status: 200, wantCalls: 1},
		{name: "not combinable with an assignee", perms: []string{p.ReadAll}, query: "unassigned=true&assignee=" + uuid.NewString(), status: 400, code: "invalid_filter"},
		{name: "not combinable with the handover queue", perms: []string{p.ReadAll}, query: "unassigned=true&assignee_status=inactive", status: 400, code: "invalid_filter"},
		{name: "a value that is not a boolean", perms: []string{p.ReadAll}, query: "unassigned=maybe", status: 400, code: "invalid_filter"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec, repo := listLeadsWith(t, poolClaims(tc.perms...), tc.query)
			require.Equal(t, tc.status, rec.Code, rec.Body.String())
			require.Equal(t, tc.wantCalls, repo.calls)
			if tc.code != "" {
				require.Contains(t, rec.Body.String(), `"error":"`+tc.code+`"`)
			}
			if tc.wantCalls == 1 {
				require.Equal(t, tc.wantPool, repo.last.UnassignedOnly)
			}
		})
	}
}

// ?handover= is the id of the handover (or bulk call) whose leads to list: a UUID, never with the pool.
func TestListLeads_HandoverFilter(t *testing.T) {
	t.Parallel()
	all := poolClaims(permission.IdentityPermissions.Crm.Leads.ReadAll)
	batch := uuid.NewString()
	rec, repo := listLeadsWith(t, all, "handover="+batch)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	require.Equal(t, batch, repo.last.BatchID)
	for _, q := range []string{"handover=not-a-uuid", "handover=" + batch + "&unassigned=true"} {
		rec, repo := listLeadsWith(t, all, q)
		require.Equal(t, 400, rec.Code, q)
		require.Contains(t, rec.Body.String(), `"error":"invalid_filter"`)
		require.Zero(t, repo.calls)
	}
}

func TestListLeads_SourceFilter(t *testing.T) {
	t.Parallel()
	all := poolClaims(permission.IdentityPermissions.Crm.Leads.ReadAll)
	for _, src := range []string{"purchased", "manual", "imported"} {
		rec, repo := listLeadsWith(t, all, "source="+src)
		require.Equal(t, 200, rec.Code, rec.Body.String())
		require.Equal(t, crmlead.Source(src), repo.last.Source)
	}
	rec, repo := listLeadsWith(t, all, "source=bought")
	require.Equal(t, 400, rec.Code)
	require.Contains(t, rec.Body.String(), `"error":"invalid_source"`)
	require.Zero(t, repo.calls)
}

// ?missing= names one customer gap (crmlead.GapFields): the converted leads that lack it.
func TestListLeads_MissingParam(t *testing.T) {
	t.Parallel()
	all := poolClaims(permission.IdentityPermissions.Crm.Leads.ReadAll)
	for _, field := range crmlead.GapFields() {
		rec, repo := listLeadsWith(t, all, "missing="+field)
		require.Equal(t, 200, rec.Code, rec.Body.String())
		require.Equal(t, field, repo.last.Missing)
	}
	rec, repo := listLeadsWith(t, all, "missing=gstin")
	require.Equal(t, 400, rec.Code)
	require.Contains(t, rec.Body.String(), `"error":"invalid_missing_filter"`)
	require.Zero(t, repo.calls)
}
