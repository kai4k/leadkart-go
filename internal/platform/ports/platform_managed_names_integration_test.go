//go:build integration

// arch-test:no-timeout-needed — one test over newHTTPFixture, which bounds its own startup; per-request
// HTTP uses t.Context().

// G2m S1 (ADR 0073 addendum): identity.roles.create/update/manage mean nothing outside the platform
// tenant, so nobody (LeadKart included) may put them on a company role or a company member's override,
// and a company can always take them off again.

package ports_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func TestHTTP_PlatformManagedNames_NeverOnACompany_AlwaysRemovable(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "managednames")
	own := owner.AccessToken
	p := permission.IdentityPermissions
	hdr := hosttest.ScopeHdr(owner.TenantID)

	role := f.CustomRole(t, own, "Inert Names", 60)
	member := f.CreateMember(t, owner, "holder")
	f.AssignRole(t, own, member.MembershipID, role)
	super := f.MintPlatformTokenWith(t, nil, true)
	operator := f.MintPlatformTokenWith(t, []string{p.Platform.RolesManage}, false)
	rolePath := "/api/v1/roles/" + role
	overridesPath := "/api/v1/users/" + member.MembershipID + "/permission-overrides"

	// S1a: LeadKart cannot confer the names on a company role or override.
	for _, n := range []string{p.Roles.Create, p.Roles.Update, p.Roles.Manage} {
		for who, tok := range map[string]string{"operator": operator, "super user": super} {
			f.WantForbidden(t, who+" grants "+n+" to a company role",
				f.DoWithHeaders(t, http.MethodPost, rolePath+"/permissions/grant", tok, ports.RolePermissionRequest{Permission: n}, hdr),
				http.StatusForbidden, "grant_exceeds_authority")
			f.WantForbidden(t, who+" replaces a company role's permissions with "+n,
				f.DoWithHeaders(t, http.MethodPut, rolePath+"/permissions", tok, ports.ReplaceRolePermissionsRequest{Permissions: []string{n}}, hdr),
				http.StatusForbidden, "grant_exceeds_authority")
			f.WantForbidden(t, who+" overrides "+n+" onto a company member",
				f.DoWithHeaders(t, http.MethodPatch, overridesPath, tok, ports.ReplaceUserPermissionOverridesRequest{Granted: []string{n}, Revoked: []string{}}, hdr),
				http.StatusForbidden, "grant_exceeds_authority")
		}
	}

	// G2n S1: a managed name does not land on a company member's REVOKED list either.
	for _, n := range []string{p.Roles.Create, p.Roles.Update, p.Roles.Manage} {
		for who, tok := range map[string]string{"owner": own, "operator": operator, "super user": super} {
			h := hdr
			if who == "owner" {
				h = nil
			}
			f.WantForbidden(t, who+" revokes "+n+" on a company member",
				f.DoWithHeaders(t, http.MethodPatch, overridesPath, tok, ports.ReplaceUserPermissionOverridesRequest{Granted: []string{}, Revoked: []string{n}}, h),
				http.StatusForbidden, "grant_exceeds_authority")
		}
	}
	// An impersonation session confers nothing managed either.
	_, sess := f.OpenImpersonation(t, owner.TenantID)
	for _, req := range []ports.ReplaceUserPermissionOverridesRequest{
		{Granted: []string{p.Roles.Update}, Revoked: []string{}},
		{Granted: []string{}, Revoked: []string{p.Roles.Update}},
	} {
		if r := f.AuthedJSON(t, http.MethodPatch, overridesPath, sess.AccessToken, req); r.Status != http.StatusForbidden {
			t.Errorf("an impersonation session confers a managed name %+v: %d %s, want 403", req, r.Status, r.Body)
		}
	}
	if st := readOverrides(t, f, own, member.MembershipID); len(st.Granted) != 0 || len(st.Revoked) != 0 {
		t.Fatalf("the refused writes left state behind: %+v", st)
	}

	// Plant the state an earlier build allowed: the role carries a name and the member holds one as an override.
	identitytest.AddRolePermission(t.Context(), t, f.Pool, role, p.Roles.Update)
	identitytest.GrantOverride(t.Context(), t, f.Pool, tenancy.ID(owner.TenantID), member.MembershipID, p.Roles.Manage, "granted")
	// A second member with a STALE managed revoke (G2n S1).
	other := f.CreateMember(t, owner, "stale")
	otherPath := "/api/v1/users/" + other.MembershipID + "/permission-overrides"
	identitytest.GrantOverride(t.Context(), t, f.Pool, tenancy.ID(owner.TenantID), other.MembershipID, p.Roles.Update, "revoked")

	// Assigning a role that carries a managed name to a company member is refused (G2m M3).
	third := f.CreateMember(t, owner, "assignee")
	for who, tok := range map[string]string{"owner": own, "operator": operator, "super user": super, "impersonation": sess.AccessToken} {
		h := hdr
		if who == "owner" || who == "impersonation" {
			h = nil
		}
		r := f.DoWithHeaders(t, http.MethodPost, "/api/v1/users/"+third.MembershipID+"/roles", tok, ports.AssignUserRoleRequest{RoleID: role}, h)
		if r.Status != http.StatusForbidden {
			t.Errorf("%s assigns a role carrying a managed name: %d %s, want 403", who, r.Status, r.Body)
		}
	}
	if ids := readUser(t, f, own, third.MembershipID).RoleIDs; slices.Contains(ids, role) {
		t.Fatalf("the refused assign left the role on the member: %v", ids)
	}

	// S1b: the company owner removes both, and the state is read back each time.
	if r := f.DoWithHeaders(t, http.MethodPatch, otherPath, own, ports.ReplaceUserPermissionOverridesRequest{Granted: []string{}, Revoked: []string{}}, nil); r.Status != http.StatusOK {
		t.Fatalf("the owner clears a stale managed revoke: %d %s, want 200", r.Status, r.Body)
	}
	if st := readOverrides(t, f, own, other.MembershipID); len(st.Granted) != 0 || len(st.Revoked) != 0 {
		t.Fatalf("the stale revoke is still there: %+v", st)
	}
	if r := f.DoWithHeaders(t, http.MethodPatch, overridesPath, own, ports.ReplaceUserPermissionOverridesRequest{Granted: []string{}, Revoked: []string{}}, nil); r.Status != http.StatusOK {
		t.Fatalf("the owner removes a managed-name override: %d %s, want 200", r.Status, r.Body)
	}
	if st := readOverrides(t, f, own, member.MembershipID); len(st.Granted) != 0 || len(st.Revoked) != 0 {
		t.Fatalf("the managed override is still there: %+v", st)
	}
	if r := f.DoWithHeaders(t, http.MethodDelete, "/api/v1/users/"+member.MembershipID+"/roles/"+role, own, nil, nil); r.Status != http.StatusOK {
		t.Fatalf("the owner revokes a role carrying a managed name: %d %s, want 200", r.Status, r.Body)
	}
	if ids := readUser(t, f, own, member.MembershipID).RoleIDs; slices.Contains(ids, role) {
		t.Fatalf("the role is still on the member: %v", ids)
	}
}

func readUser(t *testing.T, f hosttest.HTTPFixture, token, membershipID string) ports.UserDto {
	t.Helper()
	r := f.Do(t, http.MethodGet, "/api/v1/users/"+membershipID, token, nil)
	if r.Status != http.StatusOK {
		t.Fatalf("read user: %d %s", r.Status, r.Body)
	}
	var u ports.UserDto
	if err := json.Unmarshal(r.Body, &u); err != nil {
		t.Fatalf("decode user: %v", err)
	}
	return u
}

func readOverrides(t *testing.T, f hosttest.HTTPFixture, token, membershipID string) ports.UserPermissionOverridesDto {
	t.Helper()
	u := readUser(t, f, token, membershipID)
	if u.PermissionOverrides == nil {
		t.Fatalf("overrides absent for the owner read of %s", membershipID)
	}
	return *u.PermissionOverrides
}
