//go:build integration

// arch-test:no-timeout-needed — newE2EFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// G2 (ADR 0038 web contract, mutations return the updated resource): tenant,
// person and permission-request writes answer 200 with the SAME body their GET
// returns.

package main

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// sameAsGet reports whether r is 200 and its body equals what GET path returns
// now; the reason is returned when it is not.
func (f e2eFixture) sameAsGet(t *testing.T, r httpResp, getPath, token string) (bool, string) {
	t.Helper()
	if r.status != http.StatusOK {
		return false, fmt.Sprintf("%d %s, want 200", r.status, r.body)
	}
	g := f.authedJSON(t, http.MethodGet, getPath, token, nil)
	if g.status != http.StatusOK {
		return false, fmt.Sprintf("GET %s: %d %s", getPath, g.status, g.body)
	}
	if a, b := canonicalJSON(t, r.body), canonicalJSON(t, g.body); a != b {
		return false, "body differs from the GET:\n got  " + a + "\n want " + b
	}
	return true, ""
}

// wantSameAsGet fails the test when [e2eFixture.sameAsGet] says no.
func (f e2eFixture) wantSameAsGet(t *testing.T, label string, r httpResp, getPath, token string) {
	t.Helper()
	if ok, why := f.sameAsGet(t, r, getPath, token); !ok {
		t.Errorf("%s: %s", label, why)
	}
}

func canonicalJSON(t *testing.T, raw []byte) string {
	t.Helper()
	return mustJSON(t, jsonObject(t, httpResp{body: raw}))
}

func TestE2E_TenantMutations_AnswerTheUpdatedTenant(t *testing.T) {
	f := newE2EFixtureAt(t, time.Now)
	tn := f.registerAndLogin(t, "tenantdto")
	op := f.mintPlatformTokenWith(t, nil, true)
	path := "/api/v1/tenants/" + tn.TenantID
	address := map[string]any{"street": "12 MG Road", "city": "Bengaluru", "district": "Bengaluru Urban", "state": "Karnataka", "state_code": "KA", "pincode": "560001"}

	for _, tc := range []struct {
		name, method, suffix string
		token                string
		body                 any
	}{
		{"profile", http.MethodPatch, "/profile", tn.AccessToken, map[string]any{"legal_name": "Dto Legal Pvt Ltd", "display_name": "Dto Display"}},
		{"statutory", http.MethodPatch, "/statutory", tn.AccessToken, map[string]any{"gst_number": "29ABCPE1234F1Z5", "pan_number": "ABCPE1234F", "drug_licence_number": "KA-W-22B-12345"}},
		{"admin contact", http.MethodPatch, "/admin-contact", tn.AccessToken, map[string]any{"phone": "+919876543210", "address": address}},
		{"display preferences", http.MethodPatch, "/display-preferences", tn.AccessToken, map[string]any{"locale": "en-IN", "time_zone": "Asia/Kolkata", "date_format": "DD/MM/YYYY", "currency": "INR"}},
		{"settings", http.MethodPatch, "/settings", tn.AccessToken, map[string]any{"password_policy": map[string]any{"min_length": 14, "require_uppercase": true, "require_lowercase": true, "require_digit": true, "require_symbol": true, "max_failed_attempts": 5, "lockout_minutes": 30}}},
		{"suspend", http.MethodPost, "/suspend", op, map[string]any{"reason": "compliance hold"}},
		{"activate", http.MethodPost, "/activate", op, nil},
	} {
		f.wantSameAsGet(t, tc.name, f.authedJSON(t, tc.method, path+tc.suffix, tc.token, tc.body), path, tc.token)
	}
	// the last write (activate) left the company active
	if got := jsonObject(t, f.authedJSON(t, http.MethodGet, path, op, nil))["status"]; got != "active" {
		t.Errorf("status after activate = %v, want active", got)
	}
}

func TestE2E_PersonMutations_AnswerTheUpdatedPerson(t *testing.T) {
	f := newE2EFixtureAt(t, time.Now)
	tn := f.registerAndLogin(t, "persondto")
	op := f.mintPlatformTokenWith(t, nil, true)
	m := f.createMember(t, tn, "pdto")
	path := "/api/v1/platform/persons/" + m.personID

	f.wantSameAsGet(t, "profile", f.authedJSON(t, http.MethodPatch, path+"/profile", op,
		ports.UpdatePersonProfileRequest{FirstName: "Zed", LastName: "Member"}), path, op)
	f.wantSameAsGet(t, "global suspend", f.authedJSON(t, http.MethodPost, path+"/global-suspend", op,
		ports.GlobalSuspendPersonRequest{Reason: "fraud claim under review"}), path, op)
	f.wantSameAsGet(t, "lift", f.authedJSON(t, http.MethodPost, path+"/lift-global-suspension", op, nil), path, op)
	if got := jsonObject(t, f.authedJSON(t, http.MethodGet, path, op, nil))["is_globally_suspended"]; got != false {
		t.Errorf("is_globally_suspended after lift = %v, want false", got)
	}
}

func TestE2E_PermissionRequestDecisions_AnswerTheRequest(t *testing.T) {
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "prdto")
	exec := f.createMember(t, owner, "prexec")
	f.assignRole(t, owner.AccessToken, exec.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	execTok := f.loginToken(t, exec.email, exec.password)
	p := permission.IdentityPermissions

	r, approveID := f.requestElevation(t, execTok, p.Users.View)
	if r.status != http.StatusCreated {
		t.Fatalf("request: %d %s", r.status, r.body)
	}
	f.wantSameAsGet(t, "approve", f.approveRequest(t, owner.AccessToken, approveID),
		"/api/v1/permission-requests/"+approveID, owner.AccessToken)

	execTok = f.loginToken(t, exec.email, exec.password) // the approval ended the old token
	rd, denyID := f.requestElevation(t, execTok, p.Roles.View)
	if rd.status != http.StatusCreated {
		t.Fatalf("second request: %d %s", rd.status, rd.body)
	}
	f.wantSameAsGet(t, "deny", f.authedJSON(t, http.MethodPost, "/api/v1/permission-requests/"+denyID+"/deny", owner.AccessToken,
		ports.DenyPermissionRequestRequest{DecisionReason: "not now"}),
		"/api/v1/permission-requests/"+denyID, owner.AccessToken)

	_, cancelID := f.requestElevation(t, execTok, p.Crm.Leads.Read)
	f.wantSameAsGet(t, "cancel", f.authedJSON(t, http.MethodPost, "/api/v1/permission-requests/"+cancelID+"/cancel", execTok, nil),
		"/api/v1/permission-requests/"+cancelID, execTok)
}
