//go:build integration

// arch-test:no-timeout-needed — newE2EFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// ADR 0076 section 2.6, end to end: an operator needs a reason to enter a company (P3), every
// request they run there leaves one durable row naming them, the company, the route and the reason
// (P4), only a holder of platform.audit.view reads the trail, and the company's own feed never
// shows it (P5).

package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// Review G4 scope I-1: the path door (/tenants/{tenantId}/...) needs the reason and leaves the row
// exactly like the header door: the company's whole activity feed is the most sensitive read a
// support person makes.
func TestE2E_PlatformAccess_PathTenantRoutesNeedAReasonAndLeaveARow(t *testing.T) {
	f := newE2EFixtureAt(t, time.Now)
	p := permission.IdentityPermissions.Platform
	company := f.registerAndLogin(t, "pathentered")
	const (
		operatorID = "0190a000-0000-7000-8000-0000000000d1"
		auditorID  = "0190a000-0000-7000-8000-0000000000d2"
	)
	operator := mintOperatorJWTExact(t, f.Issuer, f.persons, operatorID, []string{p.TenantsView, p.TenantsManage}, false)
	auditor := mintOperatorJWTExact(t, f.Issuer, f.persons, auditorID, []string{p.TenantsView, p.AuditView}, false)
	feedPath := "/api/v1/tenants/" + company.TenantID + "/audit/events"
	profilePath := "/api/v1/tenants/" + company.TenantID + "/profile"
	noReason := map[string]string{"X-Tenant-Scope-Reason": ""}
	trail := func() []ports.PlatformAccessDto {
		t.Helper()
		r := f.authedJSON(t, http.MethodGet, "/api/v1/platform/audit/access?operator="+operatorID, auditor, nil)
		var out ports.ListPlatformAccessResponse
		if r.status != http.StatusOK || json.Unmarshal(r.body, &out) != nil {
			t.Fatalf("read trail: %d %s", r.status, r.body)
		}
		return out.Entries
	}

	if r := f.doWithHeaders(t, http.MethodGet, feedPath, operator, nil, noReason); r.status != http.StatusBadRequest || errCodeOf(r) != "tenant_scope_reason_required" {
		t.Fatalf("operator reads the feed with no reason: %d %s, want 400 tenant_scope_reason_required", r.status, r.body)
	}
	if got := trail(); len(got) != 0 {
		t.Fatalf("a refused entry left %d rows", len(got))
	}
	if r := f.doWithHeaders(t, http.MethodGet, feedPath, operator, nil, map[string]string{"X-Tenant-Scope-Reason": "support ticket 7001"}); r.status != http.StatusOK {
		t.Fatalf("operator reads the feed with a reason: %d %s", r.status, r.body)
	}
	if r := f.doWithHeaders(t, http.MethodPatch, profilePath, operator,
		ports.UpdateTenantProfileRequest{LegalName: "Entered Renamed Pvt Ltd", DisplayName: "Entered R"},
		map[string]string{"X-Tenant-Scope-Reason": "support ticket 7002"}); r.status != http.StatusOK {
		t.Fatalf("operator edits the profile with a reason: %d %s", r.status, r.body)
	}
	got := trail()
	if len(got) != 2 {
		t.Fatalf("trail has %d rows, want 2 (one read, one write): %+v", len(got), got)
	}
	byKind := map[string]ports.PlatformAccessDto{}
	for _, e := range got {
		byKind[e.Kind] = e
	}
	if rd := byKind["read"]; rd.TenantID != company.TenantID || rd.Route != "GET /api/v1/tenants/{tenantId}/audit/events" || rd.Reason != "support ticket 7001" || rd.Status != http.StatusOK {
		t.Errorf("read row = %+v", rd)
	}
	if wr := byKind["write"]; wr.TenantID != company.TenantID || wr.Method != http.MethodPatch || wr.Reason != "support ticket 7002" || wr.OperatorPersonID != operatorID {
		t.Errorf("write row = %+v", wr)
	}

	// the company's own admin on its own path leaves no row and is asked for no reason
	if r := f.doWithHeaders(t, http.MethodGet, feedPath, company.AccessToken, nil, noReason); r.status != http.StatusOK {
		t.Fatalf("company admin reads its own feed: %d %s", r.status, r.body)
	}
	if after := trail(); len(after) != 2 {
		t.Errorf("the company's own request changed the operator trail: %d rows, want 2", len(after))
	}
}

// RG2-M10 (C5-2 end to end): a LeadKart operator holding platform.tenants.view reads a company's
// commerce policy inside the company (X-Tenant-Id plus a reason): 200, and one platform-access row
// naming the route. No platform permission writes the policy: the PATCH under the same scope is 403.
func TestE2E_PlatformAccess_OperatorReadsTheCommercePolicyButCannotWriteIt(t *testing.T) {
	f := newE2EFixtureAt(t, time.Now)
	p := permission.IdentityPermissions.Platform
	company := f.registerAndLogin(t, "policyread")
	const (
		operatorID = "0190a000-0000-7000-8000-0000000000f1"
		auditorID  = "0190a000-0000-7000-8000-0000000000f2"
	)
	operator := mintOperatorJWTExact(t, f.Issuer, f.persons, operatorID, []string{p.TenantsView}, false)
	auditor := mintOperatorJWTExact(t, f.Issuer, f.persons, auditorID, []string{p.TenantsView, p.AuditView}, false)
	inside := map[string]string{"X-Tenant-Id": company.TenantID, "X-Tenant-Scope-Reason": "support ticket 7301"}

	if r := f.doWithHeaders(t, http.MethodGet, "/api/v1/company/commerce-settings", operator, nil, inside); r.status != http.StatusOK {
		t.Fatalf("operator reads the policy inside the company: %d %s, want 200", r.status, r.body)
	}
	if r := f.doWithHeaders(t, http.MethodPatch, "/api/v1/company/commerce-settings", operator,
		map[string]any{"reason": "x", "changes": map[string]any{"credit.default_terms_days": 45}}, inside); r.status != http.StatusForbidden {
		t.Fatalf("operator writes the policy inside the company: %d %s, want 403", r.status, r.body)
	}
	r := f.authedJSON(t, http.MethodGet, "/api/v1/platform/audit/access?operator="+operatorID, auditor, nil)
	var out ports.ListPlatformAccessResponse
	if r.status != http.StatusOK || json.Unmarshal(r.body, &out) != nil {
		t.Fatalf("read trail: %d %s", r.status, r.body)
	}
	read := slices.IndexFunc(out.Entries, func(e ports.PlatformAccessDto) bool {
		return e.Kind == "read" && e.Route == "GET /api/v1/company/commerce-settings" && e.TenantID == company.TenantID &&
			e.Reason == "support ticket 7301" && e.Status == http.StatusOK
	})
	if read < 0 {
		t.Errorf("no platform-access row for the policy read: %+v", out.Entries)
	}
}

// Review G4 final M-9: the by-slug read returns the same profile as GET /tenants/{id}, so it is a
// third door into a foreign company: it needs the reason and leaves the row. The company's own
// people and an operator reading their own company are asked for nothing.
func TestE2E_PlatformAccess_BySlugReadNeedsAReasonAndLeavesARow(t *testing.T) {
	f := newE2EFixtureAt(t, time.Now)
	p := permission.IdentityPermissions.Platform
	company := f.registerAndLogin(t, "byslug")
	const (
		operatorID = "0190a000-0000-7000-8000-0000000000e1"
		auditorID  = "0190a000-0000-7000-8000-0000000000e2"
	)
	operator := mintOperatorJWTExact(t, f.Issuer, f.persons, operatorID, []string{p.TenantsView}, false)
	auditor := mintOperatorJWTExact(t, f.Issuer, f.persons, auditorID, []string{p.TenantsView, p.AuditView}, false)
	path := "/api/v1/tenants/by-slug/" + company.Slug
	trail := func() []ports.PlatformAccessDto {
		t.Helper()
		r := f.authedJSON(t, http.MethodGet, "/api/v1/platform/audit/access?operator="+operatorID, auditor, nil)
		var out ports.ListPlatformAccessResponse
		if r.status != http.StatusOK || json.Unmarshal(r.body, &out) != nil {
			t.Fatalf("read trail: %d %s", r.status, r.body)
		}
		return out.Entries
	}

	if r := f.doWithHeaders(t, http.MethodGet, path, operator, nil, map[string]string{"X-Tenant-Scope-Reason": ""}); r.status != http.StatusBadRequest || errCodeOf(r) != "tenant_scope_reason_required" {
		t.Fatalf("operator reads a company by slug with no reason: %d %s, want 400 tenant_scope_reason_required", r.status, r.body)
	}
	if got := trail(); len(got) != 0 {
		t.Fatalf("a refused read left %d rows", len(got))
	}
	if r := f.doWithHeaders(t, http.MethodGet, path, operator, nil, map[string]string{"X-Tenant-Scope-Reason": "support ticket 7101"}); r.status != http.StatusOK {
		t.Fatalf("operator reads a company by slug with a reason: %d %s", r.status, r.body)
	}
	got := trail()
	if len(got) != 1 || got[0].TenantID != company.TenantID || got[0].Route != "GET /api/v1/tenants/by-slug/{slug}" ||
		got[0].Reason != "support ticket 7101" || got[0].Kind != "read" || got[0].Status != http.StatusOK {
		t.Fatalf("trail = %+v, want one read row naming the company, the route and the reason", got)
	}
	// the company's own admin is asked for no reason and leaves no operator row
	if r := f.doWithHeaders(t, http.MethodGet, path, company.AccessToken, nil, map[string]string{"X-Tenant-Scope-Reason": ""}); r.status != http.StatusOK {
		t.Fatalf("company admin reads its own company by slug: %d %s", r.status, r.body)
	}
	if after := trail(); len(after) != 1 {
		t.Errorf("the company's own read changed the operator trail: %d rows, want 1", len(after))
	}
}

func TestE2E_PlatformAccess_ReasonRowAndWhoMayRead(t *testing.T) {
	f := newE2EFixtureAt(t, time.Now)
	p := permission.IdentityPermissions.Platform
	company := f.registerAndLogin(t, "entered")
	other := f.registerAndLogin(t, "untouched")
	const (
		operatorID = "0190a000-0000-7000-8000-0000000000c1"
		auditorID  = "0190a000-0000-7000-8000-0000000000c2"
	)
	operator := mintOperatorJWTExact(t, f.Issuer, f.persons, operatorID, []string{p.TenantsView, p.UsersView}, false)
	auditor := mintOperatorJWTExact(t, f.Issuer, f.persons, auditorID, []string{p.TenantsView, p.AuditView}, false)
	userPath := "/api/v1/users/" + company.MembershipID

	enter := func(tok, tenantID, reason string) httpResp {
		return f.doWithHeaders(t, http.MethodGet, userPath, tok, nil, map[string]string{
			"X-Tenant-Id": tenantID, "X-Tenant-Scope-Reason": reason,
		})
	}
	trail := func(tok, query string) (int, ports.ListPlatformAccessResponse) {
		t.Helper()
		r := f.authedJSON(t, http.MethodGet, "/api/v1/platform/audit/access"+query, tok, nil)
		var out ports.ListPlatformAccessResponse
		if r.status == http.StatusOK && json.Unmarshal(r.body, &out) != nil {
			t.Fatalf("decode trail: %s", r.body)
		}
		return r.status, out
	}

	// P-2: no reason, no entry; the answer is the same for a company that does not exist
	for name, tenantID := range map[string]string{"a real company": company.TenantID, "an unknown company": "0190a000-0000-7000-8000-0000000000ee"} {
		if r := enter(operator, tenantID, ""); r.status != http.StatusBadRequest || errCodeOf(r) != "tenant_scope_reason_required" {
			t.Errorf("%s without a reason: %d %s, want 400 tenant_scope_reason_required", name, r.status, r.body)
		}
	}
	// P-4: an operator without platform.tenants.view does not enter at all, reason or not
	bare := mintOperatorJWTExact(t, f.Issuer, f.persons, "0190a000-0000-7000-8000-0000000000c3", []string{p.UsersView}, false)
	if r := enter(bare, company.TenantID, "support ticket 4412"); r.status != http.StatusForbidden || errCodeOf(r) != "tenant_scope_forbidden" {
		t.Errorf("an operator without platform.tenants.view: %d %s, want 403 tenant_scope_forbidden", r.status, r.body)
	}

	// P-1: one row for the request that entered, naming operator, company, route pattern, path id, answer and reason
	if r := enter(operator, company.TenantID, "support ticket 4412"); r.status != http.StatusOK {
		t.Fatalf("operator enters with a reason: %d %s", r.status, r.body)
	}
	if st, _ := trail(operator, ""); st != http.StatusForbidden {
		t.Errorf("an operator without platform.audit.view reads the trail: %d, want 403", st)
	}
	st, got := trail(auditor, "")
	if st != http.StatusOK {
		t.Fatalf("auditor reads the trail: %d", st)
	}
	if len(got.Entries) != 1 {
		t.Fatalf("trail has %d rows, want exactly 1 (refused entries leave none): %+v", len(got.Entries), got.Entries)
	}
	row := got.Entries[0]
	if row.OperatorPersonID != operatorID || row.TenantID != company.TenantID || row.Kind != "read" || row.Method != http.MethodGet ||
		row.Route != "GET /api/v1/users/{userId}" || row.Status != http.StatusOK || row.Reason != "support ticket 4412" ||
		row.PathIDs["userId"] != company.MembershipID {
		t.Errorf("trail row = %+v", row)
	}

	// filters: another operator, another company
	for query, want := range map[string]int{
		"?operator=" + operatorID: 1, "?operator=" + auditorID: 0,
		"?tenant=" + company.TenantID: 1, "?tenant=" + other.TenantID: 0,
		"?from=" + time.Now().UTC().Add(time.Hour).Format(time.RFC3339): 0,
	} {
		if st, g := trail(auditor, query); st != http.StatusOK || len(g.Entries) != want {
			t.Errorf("trail%s: %d, %d rows, want 200 and %d", query, st, len(g.Entries), want)
		}
	}
	if r := f.authedJSON(t, http.MethodGet, "/api/v1/platform/audit/access?operator=nope", auditor, nil); r.status != http.StatusBadRequest {
		t.Errorf("a bad filter: %d %s, want 400", r.status, r.body)
	}

	// P-3: the company's own feed never carries the rows
	feed := f.authedJSON(t, http.MethodGet, "/api/v1/tenants/"+company.TenantID+"/audit/events", company.AccessToken, nil)
	var events ports.ListAuditEventsResponse
	if feed.status != http.StatusOK || json.Unmarshal(feed.body, &events) != nil {
		t.Fatalf("company audit feed: %d %s", feed.status, feed.body)
	}
	actions := make([]string, 0, len(events.Events))
	for _, e := range events.Events {
		actions = append(actions, e.Action)
	}
	if slices.ContainsFunc(actions, func(a string) bool { return a == "platform.scope.read" || a == "platform.scope.write" }) {
		t.Errorf("the company's own audit feed shows platform-access rows: %v", actions)
	}
}
