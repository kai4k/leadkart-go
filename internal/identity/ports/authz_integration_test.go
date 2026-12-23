//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// Authorization end-to-end tests (ADR 0036 / ADR 0068): a plain member must
// not reach identity management routes or escalate; the CompanyOwner manages
// through the tenant.admin implication; nobody may modify themselves.

package ports_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func TestHTTP_Authz_MemberCannotEscalateButCanSelfServe(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "authz")
	memberID, memberTok := f.CreateMemberAndLogin(t, owner, "member")
	ownerRole := f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.CompanyOwner)

	denied := []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "/api/v1/users", nil},
		{http.MethodGet, "/api/v1/roles", nil},
		{http.MethodPost, "/api/v1/users/" + memberID + "/roles", ports.AssignUserRoleRequest{RoleID: ownerRole}},
		{http.MethodPatch, "/api/v1/users/" + memberID + "/permission-overrides", ports.ReplaceUserPermissionOverridesRequest{Granted: []string{"tenant.admin"}, Revoked: []string{}}},
		{http.MethodPost, "/api/v1/roles", ports.CreateRoleRequest{Name: "Escalator", HierarchyLevel: 50}},
		{http.MethodPost, "/api/v1/roles/" + ownerRole + "/permissions/grant", ports.RolePermissionRequest{Permission: "identity.users.view"}},
		{http.MethodGet, "/api/v1/tenants/" + owner.TenantID, nil},
		{http.MethodGet, "/api/v1/tenants/" + owner.TenantID + "/audit/events", nil},
	}
	for _, d := range denied {
		if resp := f.AuthedJSON(t, d.method, d.path, memberTok, d.body); resp.Status != http.StatusForbidden {
			t.Errorf("member %s %s: %d %s, want 403", d.method, d.path, resp.Status, resp.Body)
		}
	}
	if resp := f.AuthedJSON(t, http.MethodGet, "/api/v1/users/"+memberID, memberTok, nil); resp.Status != http.StatusOK {
		t.Errorf("self read: %d %s", resp.Status, resp.Body)
	}
	if resp := f.AuthedJSON(t, http.MethodPatch, "/api/v1/users/"+memberID+"/profile", memberTok,
		ports.UpdateUserProfileRequest{Designation: "Rep"}); resp.Status != http.StatusOK {
		t.Errorf("self profile: %d %s", resp.Status, resp.Body)
	}
}

func TestHTTP_Authz_CompanyOwnerManagesViaTenantAdmin(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "owner")
	memberID, _ := f.CreateMemberAndLogin(t, owner, "staff")
	for _, path := range []string{"/api/v1/users", "/api/v1/roles", "/api/v1/tenants/" + owner.TenantID} {
		if resp := f.AuthedJSON(t, http.MethodGet, path, owner.AccessToken, nil); resp.Status != http.StatusOK {
			t.Errorf("owner GET %s: %d %s", path, resp.Status, resp.Body)
		}
	}
	salesExec := f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive)
	if resp := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+memberID+"/roles", owner.AccessToken,
		ports.AssignUserRoleRequest{RoleID: salesExec}); resp.Status != http.StatusOK {
		t.Errorf("owner assigns role: %d %s", resp.Status, resp.Body)
	}
	resp := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+owner.MembershipID+"/departures", owner.AccessToken,
		ports.MarkUserLeftRequest{Reason: "self lockout attempt"})
	if resp.Status != http.StatusForbidden || hosttest.DecodeError(t, resp.Body).Error != "self_modification_forbidden" {
		t.Errorf("owner self-deactivate: %d %s", resp.Status, resp.Body)
	}
}

// The self-target gate compares ids as UUID values: spelling the caller's own
// membership id differently (upper case, urn prefix, no hyphens) must not
// bypass it, even though the handler/repository normalise the same spelling.
func TestHTTP_Authz_SelfTargetCannotBeBypassedBySpelling(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "selfspell")
	salesExec := f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive)
	before := f.GetUser(t, owner.AccessToken, owner.MembershipID)
	spellings := map[string]string{
		"uppercase":  strings.ToUpper(owner.MembershipID),
		"urn":        "urn:uuid:" + owner.MembershipID,
		"hyphenless": strings.ReplaceAll(owner.MembershipID, "-", ""),
		"braces":     "%7B" + owner.MembershipID + "%7D",
	}
	for name, own := range spellings {
		deact := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+own+"/departures", owner.AccessToken,
			ports.MarkUserLeftRequest{Reason: "self lockout attempt"})
		if deact.Status != http.StatusForbidden || hosttest.DecodeError(t, deact.Body).Error != "self_modification_forbidden" {
			t.Errorf("%s deactivate: %d %s, want 403 self_modification_forbidden", name, deact.Status, deact.Body)
		}
		assign := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+own+"/roles", owner.AccessToken,
			ports.AssignUserRoleRequest{RoleID: salesExec})
		if assign.Status != http.StatusForbidden || hosttest.DecodeError(t, assign.Body).Error != "self_modification_forbidden" {
			t.Errorf("%s assign role: %d %s, want 403 self_modification_forbidden", name, assign.Status, assign.Body)
		}
	}
	// The rejections must also have had no effect: still active, same roles.
	after := f.GetUser(t, owner.AccessToken, owner.MembershipID)
	if after.Status != before.Status || after.Status != "active" {
		t.Errorf("owner status = %q (was %q), want unchanged \"active\"", after.Status, before.Status)
	}
	if !slices.Equal(after.RoleIDs, before.RoleIDs) {
		t.Errorf("owner role set changed: %v -> %v", before.RoleIDs, after.RoleIDs)
	}
}

// Ids in the request BODY are compared as UUID values too: spelling a
// member's own id differently as manager_id must be rejected exactly like the
// canonical self-manager attempt, and re-assigning an already-assigned role
// through another spelling of role_id must behave exactly like the canonical
// repeat (no error, no duplicate assignment).
func TestHTTP_Authz_BodyIDSpellingCannotBypassDomainRules(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "bodyspell")
	memberID, _ := f.CreateMemberAndLogin(t, owner, "bodymember")
	salesExec := f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive)

	managerPath := "/api/v1/users/" + memberID + "/manager"
	canon := f.AuthedJSON(t, http.MethodPut, managerPath, owner.AccessToken, ports.AssignUserManagerRequest{ManagerID: memberID})
	if canon.Status != http.StatusUnprocessableEntity {
		t.Fatalf("canonical self-manager: %d %s, want 422", canon.Status, canon.Body)
	}
	for name, mgr := range map[string]string{
		"uppercase":  strings.ToUpper(memberID),
		"urn":        "urn:uuid:" + memberID,
		"hyphenless": strings.ReplaceAll(memberID, "-", ""),
		"braces":     "{" + memberID + "}",
	} {
		resp := f.AuthedJSON(t, http.MethodPut, managerPath, owner.AccessToken, ports.AssignUserManagerRequest{ManagerID: mgr})
		if resp.Status != canon.Status || hosttest.DecodeErrorCode(t, resp.Body) != hosttest.DecodeErrorCode(t, canon.Body) {
			t.Errorf("%s self-manager: %d %s, want same as canonical %d %s", name, resp.Status, resp.Body, canon.Status, canon.Body)
		}
	}
	if u := f.GetUser(t, owner.AccessToken, memberID); u.ReportsTo != "" {
		t.Errorf("member reports_to = %q after rejected attempts, want empty", u.ReportsTo)
	}

	rolesPath := "/api/v1/users/" + memberID + "/roles"
	first := f.AuthedJSON(t, http.MethodPost, rolesPath, owner.AccessToken, ports.AssignUserRoleRequest{RoleID: salesExec})
	repeat := f.AuthedJSON(t, http.MethodPost, rolesPath, owner.AccessToken, ports.AssignUserRoleRequest{RoleID: salesExec})
	if first.Status != http.StatusOK || repeat.Status != first.Status {
		t.Fatalf("canonical assign/repeat: %d / %d", first.Status, repeat.Status)
	}
	for name, rid := range map[string]string{
		"uppercase":  strings.ToUpper(salesExec),
		"urn":        "urn:uuid:" + salesExec,
		"hyphenless": strings.ReplaceAll(salesExec, "-", ""),
	} {
		resp := f.AuthedJSON(t, http.MethodPost, rolesPath, owner.AccessToken, ports.AssignUserRoleRequest{RoleID: rid})
		if resp.Status != repeat.Status {
			t.Errorf("%s repeat assign: %d %s, want %d like the canonical repeat", name, resp.Status, resp.Body, repeat.Status)
		}
	}
	got := f.GetUser(t, owner.AccessToken, memberID)
	n := 0
	for _, r := range got.RoleIDs {
		if r == salesExec {
			n++
		}
	}
	if n != 1 {
		t.Errorf("role %s assigned %d times, want exactly once (role_ids=%v)", salesExec, n, got.RoleIDs)
	}
}
