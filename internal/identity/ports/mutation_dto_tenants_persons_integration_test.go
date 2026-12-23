//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// G2 (ADR 0074, mutations return the updated resource): tenant,
// person and permission-request writes answer 200 with the SAME body their GET
// returns.

package ports_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func TestHTTP_TenantMutations_AnswerTheUpdatedTenant(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	tn := f.RegisterAndLogin(t, "tenantdto")
	op := f.MintPlatformTokenWith(t, nil, true)
	path := "/api/v1/tenants/" + tn.TenantID
	address := map[string]any{"street": "12 MG Road", "city": "Bengaluru", "district": "Bengaluru Urban", "state": "Karnataka", "state_code": "KA", "pincode": "560001"}

	for _, tc := range []struct {
		name, method, suffix string
		token                string
		body                 any
	}{
		{"profile", http.MethodPatch, "/profile", tn.AccessToken, map[string]any{"legal_name": "Dto Legal Pvt Ltd", "display_name": "Dto Display"}},
		{"statutory", http.MethodPatch, "/statutory", tn.AccessToken, map[string]any{"gst_number": "29ABCPE1234F1Z5", "pan_number": "ABCPE1234F"}},
		{"admin contact", http.MethodPatch, "/admin-contact", tn.AccessToken, map[string]any{"phone": "+919876543210", "address": address}},
		{"display preferences", http.MethodPatch, "/display-preferences", tn.AccessToken, map[string]any{"locale": "en-IN", "time_zone": "Asia/Kolkata", "date_format": "DD/MM/YYYY", "currency": "INR"}},
		{"settings", http.MethodPatch, "/settings", tn.AccessToken, map[string]any{"password_policy": map[string]any{"min_length": 14, "require_uppercase": true, "require_lowercase": true, "require_digit": true, "require_symbol": true, "max_failed_attempts": 5, "lockout_minutes": 30}}},
		{"suspend", http.MethodPost, "/suspend", op, map[string]any{"reason": "compliance hold"}},
		{"activate", http.MethodPost, "/activate", op, nil},
	} {
		f.WantSameAsGet(t, tc.name, f.AuthedJSON(t, tc.method, path+tc.suffix, tc.token, tc.body), path, tc.token)
	}
	// the last write (activate) left the company active
	if got := hosttest.JsonObject(t, f.AuthedJSON(t, http.MethodGet, path, op, nil))["status"]; got != "active" {
		t.Errorf("status after activate = %v, want active", got)
	}
}

func TestHTTP_PersonMutations_AnswerTheUpdatedPerson(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	tn := f.RegisterAndLogin(t, "persondto")
	op := f.MintPlatformTokenWith(t, nil, true)
	m := f.CreateMember(t, tn, "pdto")
	path := "/api/v1/platform/persons/" + m.PersonID

	f.WantSameAsGet(t, "profile", f.AuthedJSON(t, http.MethodPatch, path+"/profile", op,
		ports.UpdatePersonProfileRequest{FirstName: "Zed", LastName: "Member"}), path, op)
	f.WantSameAsGet(t, "global suspend", f.AuthedJSON(t, http.MethodPost, path+"/global-suspend", op,
		ports.GlobalSuspendPersonRequest{Reason: "fraud claim under review"}), path, op)
	f.WantSameAsGet(t, "lift", f.AuthedJSON(t, http.MethodPost, path+"/lift-global-suspension", op, nil), path, op)
	if got := hosttest.JsonObject(t, f.AuthedJSON(t, http.MethodGet, path, op, nil))["is_globally_suspended"]; got != false {
		t.Errorf("is_globally_suspended after lift = %v, want false", got)
	}
}

func TestHTTP_PermissionRequestDecisions_AnswerTheRequest(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "prdto")
	exec := f.CreateMember(t, owner, "prexec")
	f.AssignRole(t, owner.AccessToken, exec.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	execTok := f.LoginToken(t, exec.Email, exec.Password)
	p := permission.IdentityPermissions

	r, approveID := f.RequestElevation(t, execTok, p.Users.View)
	if r.Status != http.StatusCreated {
		t.Fatalf("request: %d %s", r.Status, r.Body)
	}
	f.WantSameAsGet(t, "approve", f.ApproveRequest(t, owner.AccessToken, approveID),
		"/api/v1/permission-requests/"+approveID, owner.AccessToken)

	execTok = f.LoginToken(t, exec.Email, exec.Password) // the approval ended the old token
	rd, denyID := f.RequestElevation(t, execTok, p.Roles.View)
	if rd.Status != http.StatusCreated {
		t.Fatalf("second request: %d %s", rd.Status, rd.Body)
	}
	f.WantSameAsGet(t, "deny", f.AuthedJSON(t, http.MethodPost, "/api/v1/permission-requests/"+denyID+"/deny", owner.AccessToken,
		ports.DenyPermissionRequestRequest{DecisionReason: "not now"}),
		"/api/v1/permission-requests/"+denyID, owner.AccessToken)

	_, cancelID := f.RequestElevation(t, execTok, p.Crm.Leads.Read)
	f.WantSameAsGet(t, "cancel", f.AuthedJSON(t, http.MethodPost, "/api/v1/permission-requests/"+cancelID+"/cancel", execTok, nil),
		"/api/v1/permission-requests/"+cancelID, execTok)
}
