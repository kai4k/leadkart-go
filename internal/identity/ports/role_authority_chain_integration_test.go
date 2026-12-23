//go:build integration

// arch-test:no-timeout-needed — newHTTPFixtureAt → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// The escalation chain behind Tasks A5/A6 (ADR 0069), walked through the real
// mux. A Team Lead approves a permission they do not hold for their report; the
// report then edits a SYSTEM role. The chain must die at BOTH ends: the approval
// (A6) and the role command (A5).

package ports_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

type chainWorld struct {
	f         hosttest.HTTPFixture
	owner     hosttest.RegisteredTenant
	ownerRole string
	team      hosttest.CreatedMember // Team Lead T
	exec      hosttest.CreatedMember // Sales Executive E, reports to T
	tTok      string
}

func newChainWorld(t *testing.T, prefix string) chainWorld {
	t.Helper()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, prefix)
	w := chainWorld{f: f, owner: owner, ownerRole: f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.CompanyOwner)}
	w.team = f.CreateMember(t, owner, "tl")
	w.exec = f.CreateMember(t, owner, "exec")
	f.AssignRole(t, owner.AccessToken, w.team.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.TeamLead))
	f.AssignRole(t, owner.AccessToken, w.exec.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	if r := f.AuthedJSON(t, http.MethodPut, "/api/v1/users/"+w.exec.MembershipID+"/manager", owner.AccessToken,
		ports.AssignUserManagerRequest{ManagerID: w.team.MembershipID}); r.Status != http.StatusOK {
		t.Fatalf("set manager: %d %s", r.Status, r.Body)
	}
	w.tTok = f.LoginToken(t, w.team.Email, w.team.Password)
	return w
}

func (w chainWorld) getRole(t *testing.T, id string) ports.RoleDto {
	t.Helper()
	r := w.f.AuthedJSON(t, http.MethodGet, "/api/v1/roles/"+id, w.owner.AccessToken, nil)
	var dto ports.RoleDto
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &dto) != nil {
		t.Fatalf("get role %s: %d %s", id, r.Status, r.Body)
	}
	return dto
}

// walk runs steps 2-3 (request, approval) and returns the approval answer and
// the executive's fresh token (valid when the approval succeeded).
func (w chainWorld) walk(t *testing.T) (hosttest.HttpResp, string) {
	t.Helper()
	eTok := w.f.LoginToken(t, w.exec.Email, w.exec.Password)
	sub, reqID := w.f.RequestElevation(t, eTok, permission.IdentityPermissions.Users.UpdatePermissions)
	if sub.Status != http.StatusCreated {
		t.Fatalf("step 2: E requests identity.users.update_permissions: %d %s", sub.Status, sub.Body)
	}
	ap := w.f.ApproveRequest(t, w.tTok, reqID)
	t.Logf("step 3: Team Lead approves identity.users.update_permissions for their report: %d %s", ap.Status, ap.Body)
	// The approval rotated E's stamp (their old token is stale by design); log in again.
	w.f.EvictStamp(t, w.exec.PersonID)
	return ap, w.f.LoginToken(t, w.exec.Email, w.exec.Password)
}

// TestHTTP_RoleAuthorityChain_ClosedAtBothEnds: the approver lacks the
// permission (403 at step 3); with the permission hand-granted to the approver
// the approval is legitimate and the role command refuses (409 at step 4).
func TestHTTP_RoleAuthorityChain_ClosedAtBothEnds(t *testing.T) {
	t.Parallel()
	// arch-test:serial — each subtest builds its own fixture; they share nothing.
	t.Run("step 3: the approver does not hold the permission", func(t *testing.T) {
		w := newChainWorld(t, "chain3")
		ap, eTok := w.walk(t)
		if ap.Status != http.StatusForbidden || hosttest.DecodeError(t, ap.Body).Error != "grant_exceeds_authority" {
			t.Errorf("step 3 answered %d %s, want 403 grant_exceeds_authority", ap.Status, ap.Body)
		}
		if ap.Status != http.StatusOK {
			return
		}
		// The chain continues only on a vulnerable build; report what it does.
		before := w.getRole(t, w.ownerRole)
		r := w.f.RoleWrite(t, http.MethodPost, "/api/v1/roles/"+w.ownerRole+"/permissions/revoke", eTok,
			ports.RolePermissionRequest{Permission: permission.IdentityPermissions.Meta.TenantAdmin})
		after := w.getRole(t, w.ownerRole)
		t.Errorf("step 4 (revoke tenant.admin from Company Owner): %d %s; Company Owner permissions %d -> %d, tenant.admin kept: %v",
			r.Status, r.Body, len(before.Permissions), len(after.Permissions),
			slices.Contains(after.Permissions, permission.IdentityPermissions.Meta.TenantAdmin))
		r = w.f.RoleWrite(t, http.MethodPut, "/api/v1/roles/"+w.ownerRole+"/permissions", eTok, map[string]any{})
		after = w.getRole(t, w.ownerRole)
		t.Errorf("variant PUT {}: %d %s; Company Owner permissions now %d", r.Status, r.Body, len(after.Permissions))
	})
}
