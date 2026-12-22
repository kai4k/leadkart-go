//go:build integration

// arch-test:no-timeout-needed — newE2EFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

// GET /data-completeness over the real wiring (workbook importer Task 12): every module's counter, the
// import inbox and the company's own gaps answer one read; the gate is home.data_completeness.view
// (implied by tenant.admin: the counts are company-wide, so no own- or team-scope role holds it), and LeadKart staff read a company's inside its scope.
package main

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	homequery "github.com/leadkart/leadkart-go/internal/home/app/query"
	"github.com/leadkart/leadkart-go/internal/home/ports"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

func TestE2E_DataCompleteness_GateAndWiring(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	owner := f.registerAndLogin(t, "complete")
	get := func(tok string, hdr map[string]string) httpResp {
		t.Helper()
		return f.doWithHeaders(t, http.MethodGet, "/api/v1/data-completeness", tok, nil, hdr)
	}

	r := get(owner.AccessToken, nil)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	got := decodeInto[ports.DataCompletenessDto](t, r.body)
	kinds := make([]completeness.Kind, 0, len(got.Kinds))
	for _, k := range got.Kinds {
		kinds = append(kinds, k.Kind)
		require.Zero(t, k.Total, "a new company holds no %s", k.Kind)
	}
	require.Equal(t, []completeness.Kind{completeness.KindProduct, completeness.KindBatch, completeness.KindSupplier, completeness.KindCustomer,
		completeness.KindOpeningReceivable, completeness.KindOpeningPayable}, kinds)
	require.Equal(t, []homequery.FieldCompleteness{}, got.Fields)
	require.Equal(t, []homequery.ToFixCompleteness{}, got.ToFix)
	require.NotEmpty(t, got.Company.Missing, "a company registered with its name only misses its statutory fields")
	for _, g := range got.Company.Missing {
		want := completeness.GapOf(completeness.KindCompany, g.Field).Blocks
		if want == nil {
			want = []completeness.Action{}
		}
		require.Equal(t, want, g.Blocks, g.Field)
	}

	// The counts are company-wide, so only a full-scope (tenant.admin) role reads them: an own-scope
	// Office Executive and a team-scope Sales Manager are refused.
	for handle, name := range map[string]string{
		"officeexec":   role.SystemRoles.Tenant.OfficeExecutive,
		"salesmanager": role.SystemRoles.Tenant.SalesManager,
	} {
		m := f.createMember(t, owner, handle)
		f.assignRole(t, owner.AccessToken, m.membershipID, f.roleIDByName(t, owner.AccessToken, name))
		r = get(f.loginToken(t, m.email, m.password), nil)
		require.Equal(t, http.StatusForbidden, r.status, "%s: %s", name, r.body)
	}

	p := permission.IdentityPermissions
	operator := mintOperatorJWTExact(t, f, "", []string{p.Platform.TenantsView}, false)
	r = get(operator, scopeHdr(owner.TenantID))
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	require.Equal(t, got, decodeInto[ports.DataCompletenessDto](t, r.body), "staff read the company's, inside its scope")
}
