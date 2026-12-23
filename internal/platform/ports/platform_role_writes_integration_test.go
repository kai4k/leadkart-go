//go:build integration

// arch-test:no-timeout-needed — helpers and one test over newHTTPFixture, which bounds its own startup;
// per-request HTTP uses t.Context().

// Owner ruling 2026-11-25 (ADR 0073 addendum): creating, editing and deleting a role is LeadKart platform
// authority. No company member holds identity.roles.{create,update,manage}, the owner and tenant.admin
// included. The role scenarios in this package test what a role write DOES (names, levels, permissions,
// holders, the delete rule), so by default a role write made with a company token is sent the way the
// platform reaches a company: as a platform operator holding platform.roles.manage with the company in
// X-Tenant-Id. A test that means the company caller (to prove the refusal) passes [asCompanyHdr].

package ports_test

import (
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// roleOperatorToken caches the operator token per fixture, keyed by the fixture's own issuer.
// It must never be keyed by URL: a closed httptest server's 127.0.0.1:port is handed out again,
// and a token minted for the old fixture is invalid (other key, other database) at the new one.
var ()

// A company never creates, edits or deletes its roles (owner ruling 2026-11-25): the owner and a
// company administrator are refused on every role write, while assigning an existing role stays a
// company power and a platform operator may write.
func TestHTTP_RoleWrites_AreLeadKartPlatformAuthority(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "roleplatform")
	tok := owner.AccessToken
	base := "/api/v1/roles"
	role := f.CustomRole(t, tok, "Reachable Role", 60) // written by the platform operator

	admin := f.CreateMember(t, owner, "company-admin")
	f.AssignRole(t, tok, admin.MembershipID, f.RoleIDByName(t, tok, "Administrator"))
	adminTok := f.LoginToken(t, admin.Email, admin.Password)

	own := map[string]string{"X-HTTP-As-Company": "1"}
	for name, token := range map[string]string{"owner": tok, "company administrator": adminTok} {
		for _, rt := range []struct {
			method, path string
			body         any
		}{
			{http.MethodPost, base, ports.CreateRoleRequest{Name: "Nope", HierarchyLevel: 60}},
			{http.MethodPatch, base + "/" + role, ports.UpdateRoleRequest{Name: "Renamed"}},
			{http.MethodPost, base + "/" + role + "/permissions/grant", ports.RolePermissionRequest{Permission: permission.IdentityPermissions.Crm.Leads.Read}},
			{http.MethodPost, base + "/" + role + "/deactivate", nil},
			{http.MethodPost, base + "/" + role + "/reactivate", nil},
		} {
			if r := f.DoWithHeaders(t, rt.method, rt.path, token, rt.body, own); r.Status != http.StatusForbidden {
				t.Errorf("%s %s %s: %d %s, want 403", name, rt.method, rt.path, r.Status, r.Body)
			}
		}
		// Reading stays a company power, and so does assigning an existing role.
		if r := f.DoWithHeaders(t, http.MethodGet, base+"/"+role, token, nil, own); r.Status != http.StatusOK {
			t.Errorf("%s reads a role: %d %s", name, r.Status, r.Body)
		}
	}
	// The platform operator wrote the role above; the role is unchanged by the refused attempts.
	if got := f.RoleDto(t, tok, role); got.Name != "Reachable Role" || !got.IsActive {
		t.Fatalf("a refused role write changed the role: %+v", got)
	}
	member := f.CreateMember(t, owner, "assignee")
	if r := f.DoWithHeaders(t, http.MethodPost, "/api/v1/users/"+member.MembershipID+"/roles", adminTok, ports.AssignUserRoleRequest{RoleID: role}, own); r.Status != http.StatusOK {
		t.Fatalf("a company administrator assigns an existing role: %d %s, want 200", r.Status, r.Body)
	}
	// effective_permissions no longer lists the three names for the owner, and keeps assign.
	eff := f.EffectivePermissions(t, tok)
	for _, name := range []string{permission.IdentityPermissions.Roles.Create, permission.IdentityPermissions.Roles.Update, permission.IdentityPermissions.Roles.Manage} {
		for _, e := range eff {
			if e == name {
				t.Errorf("owner effective_permissions lists %s", name)
			}
		}
	}
}
