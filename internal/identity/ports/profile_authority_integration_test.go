//go:build integration

// arch-test:no-timeout-needed — newHTTPFixtureAt → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// Hierarchy round 4: editing ANOTHER member's profile is an authority decision
// (the caller must strictly outrank them). identity.users.update alone used to
// let an HR Manager rewrite an owner's profile.

package ports_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func TestHTTP_ProfileEdit_OtherMembersAreRankGated(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "profile-rank")
	roleID := func(name string) string { return f.RoleIDByName(t, owner.AccessToken, name) }
	hr := f.CreateMember(t, owner, "hr")
	f.AssignRole(t, owner.AccessToken, hr.MembershipID, roleID(role.SystemRoles.Tenant.HrManager))
	peer := f.CreateMember(t, owner, "peer")
	f.AssignRole(t, owner.AccessToken, peer.MembershipID, roleID(role.SystemRoles.Tenant.SalesManager))
	exec := f.CreateMember(t, owner, "exec")
	f.AssignRole(t, owner.AccessToken, exec.MembershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
	hrTok := f.LoginToken(t, hr.Email, hr.Password)
	execTok := f.LoginToken(t, exec.Email, exec.Password)
	body := ports.UpdateUserProfileRequest{Designation: "Edited", Department: "Edited", StatusMessage: "edited by test"}
	patch := func(tok string, m string) hosttest.HttpResp {
		return f.AuthedJSON(t, http.MethodPatch, "/api/v1/users/"+m+"/profile", tok, body)
	}

	f.WantForbidden(t, "HR Manager edits the owner's profile", patch(hrTok, owner.MembershipID), http.StatusForbidden, "insufficient_rank")
	f.WantForbidden(t, "HR Manager edits a peer manager's profile", patch(hrTok, peer.MembershipID), http.StatusForbidden, "insufficient_rank")
	if u := f.GetUser(t, owner.AccessToken, owner.MembershipID); u.Designation == "Edited" {
		t.Error("the refused edit changed the owner's profile")
	}
	if r := patch(hrTok, exec.MembershipID); r.Status != http.StatusOK {
		t.Errorf("HR Manager edits an executive's profile: %d %s, want 200", r.Status, r.Body)
	}
	if r := patch(execTok, exec.MembershipID); r.Status != http.StatusOK {
		t.Errorf("an executive edits their own profile: %d %s, want 200 (self-edit unchanged)", r.Status, r.Body)
	}
	// The owner edits anyone's profile (owners may act on owners).
	if r := patch(owner.AccessToken, peer.MembershipID); r.Status != http.StatusOK {
		t.Errorf("the owner edits a manager's profile: %d %s, want 200", r.Status, r.Body)
	}
}
