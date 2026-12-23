//go:build integration

// arch-test:no-timeout-needed — newHTTPFixtureAt → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// ADR 0069 A6: approving and denying a permission request is decided by the
// authority policy under the tenant lock, in the order existence -> authority ->
// state; who may SEE a request and which requests are in an approver's queue
// follow the same policy. One scenario per rule, through the real mux.

package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func TestHTTP_PermissionRequests_ApprovalDecidedByPolicy(t *testing.T) {
	t.Parallel()
	w := hosttest.NewPRHTTP(t)
	f := w.F
	p := permission.IdentityPermissions

	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("a manager approves a held permission for a report; the grant is exactly that permission", func(t *testing.T) {
		e, eTok := w.Exec(t)
		sub, id := f.RequestElevation(t, eTok, p.Tasks.WorkItems.Reassign)
		if sub.Status != http.StatusCreated {
			t.Fatalf("submit: %d %s", sub.Status, sub.Body)
		}
		if r := w.Decide(t, "approve", w.TlTok, id); r.Status != http.StatusOK {
			t.Fatalf("approve: %d %s", r.Status, r.Body)
		}
		if u := f.GetUser(t, w.Owner.AccessToken, e.MembershipID); u.Status != "active" {
			t.Errorf("requester status %q", u.Status)
		}
		// The approval ended the requester's old token (stamp evicted at commit): sign in again.
		eTok = f.LoginToken(t, e.Email, e.Password)
		got := f.AuthedJSON(t, http.MethodGet, "/api/v1/permission-requests/"+id, eTok, nil)
		var dto ports.PermissionRequestDto
		if err := json.Unmarshal(got.Body, &dto); err != nil || dto.State != "approved" || dto.ApproverMembershipID != w.Tl.MembershipID {
			t.Errorf("request after approval: %d %s", got.Status, got.Body)
		}
	})
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("the chain: a manager cannot approve a permission they do not hold", func(t *testing.T) {
		_, eTok := w.Exec(t)
		_, id := f.RequestElevation(t, eTok, p.Users.UpdatePermissions)
		r := w.Decide(t, "approve", w.TlTok, id)
		f.WantForbidden(t, "Team Lead approves identity.users.update_permissions", r, http.StatusForbidden, "grant_exceeds_authority")
		got := f.AuthedJSON(t, http.MethodGet, "/api/v1/permission-requests/"+id, eTok, nil)
		var dto ports.PermissionRequestDto
		if err := json.Unmarshal(got.Body, &dto); err != nil || dto.State != "pending" {
			t.Errorf("request after the refused approval: %d %s, want pending", got.Status, got.Body)
		}
	})
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("a manager who is not the requester's manager is not an approver", func(t *testing.T) {
		_, eTok := w.Exec(t)
		_, id := f.RequestElevation(t, eTok, p.Tasks.WorkItems.Reassign)
		r := w.Decide(t, "approve", w.MgrTok, id)
		// the Sales Manager outranks the executive, but is not their manager
		f.WantForbidden(t, "unrelated manager approves", r, http.StatusNotFound, "permission_request_not_found")
		r = w.Decide(t, "deny", w.MgrTok, id)
		f.WantForbidden(t, "unrelated manager denies", r, http.StatusNotFound, "permission_request_not_found")
	})
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("a peer cannot approve a peer's request", func(t *testing.T) {
		_, id := f.RequestElevation(t, w.TlTok, p.Tasks.WorkItems.Reassign)
		r := w.Decide(t, "approve", w.PeerTk, id)
		f.WantForbidden(t, "peer approves", r, http.StatusNotFound, "permission_request_not_found")
	})
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("self approval is refused", func(t *testing.T) {
		_, id := f.RequestElevation(t, w.TlTok, p.Crm.Leads.ReadAll)
		r := w.Decide(t, "approve", w.TlTok, id)
		f.WantForbidden(t, "self approval", r, http.StatusForbidden, "self_modification_forbidden")
		r = w.Decide(t, "deny", w.TlTok, id)
		f.WantForbidden(t, "self denial", r, http.StatusForbidden, "self_modification_forbidden")
	})
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("an Administrator without tenant.admin approves day-to-day work but not the must-hold set", func(t *testing.T) {
		e, eTok := w.Exec(t)
		_, day := f.RequestElevation(t, eTok, p.Tasks.WorkItems.Reassign)
		if r := w.Decide(t, "approve", w.AdTok, day); r.Status != http.StatusOK {
			t.Errorf("admin approves a day-to-day permission for a user: %d %s", r.Status, r.Body)
		}
		// The approval ended the requester's old token (stamp evicted at commit): sign in again.
		eTok = f.LoginToken(t, e.Email, e.Password)
		_, must := f.RequestElevation(t, eTok, p.Users.UpdatePermissions)
		r := w.Decide(t, "approve", w.AdTok, must)
		f.WantForbidden(t, "admin approves identity.users.update_permissions it does not hold", r, http.StatusForbidden, "grant_exceeds_authority")
		// denying needs eligibility only
		if r := w.Decide(t, "deny", w.AdTok, must); r.Status != http.StatusOK {
			t.Errorf("admin denies a must-hold request: %d %s", r.Status, r.Body)
		}
	})
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("an impersonation session cannot decide or submit", func(t *testing.T) {
		_, eTok := w.Exec(t)
		_, id := f.RequestElevation(t, eTok, p.Tasks.WorkItems.Reassign)
		// A real session (the request gate keeps an impersonation token alive only while its session is).
		opTok := hosttest.MintOperatorJWTExact(t, f, "", []string{p.Platform.ImpersonationManage, p.Platform.TenantsView}, false)
		sess := f.AuthedJSON(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", opTok,
			ports.CreateImpersonationSessionRequest{TargetTenantID: w.Owner.TenantID, Reason: "support ticket 4711", DurationMinutes: 30})
		if sess.Status != http.StatusCreated {
			t.Fatalf("create session: %d %s", sess.Status, sess.Body)
		}
		var created ports.CreateImpersonationSessionResponse
		if err := json.Unmarshal(sess.Body, &created); err != nil {
			t.Fatalf("decode session: %v", err)
		}
		imp := created.AccessToken
		f.WantForbidden(t, "approve while impersonating", w.Decide(t, "approve", imp, id), http.StatusForbidden, "impersonation_not_allowed")
		f.WantForbidden(t, "deny while impersonating", w.Decide(t, "deny", imp, id), http.StatusForbidden, "impersonation_not_allowed")
		sub, _ := f.RequestElevation(t, imp, p.Crm.Leads.ReadAll)
		f.WantForbidden(t, "submit while impersonating", sub, http.StatusForbidden, "impersonation_not_allowed")
	})
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("authority is decided before state: a stranger learns nothing about a decided request", func(t *testing.T) {
		_, eTok := w.Exec(t)
		_, id := f.RequestElevation(t, eTok, p.Tasks.WorkItems.Reassign)
		if r := w.Decide(t, "deny", w.TlTok, id); r.Status != http.StatusOK {
			t.Fatalf("deny: %d %s", r.Status, r.Body)
		}
		f.WantForbidden(t, "eligible approver, decided request", w.Decide(t, "approve", w.TlTok, id), http.StatusConflict, "permission_request_not_pending")
		f.WantForbidden(t, "stranger, decided request", w.Decide(t, "approve", w.PeerTk, id), http.StatusNotFound, "permission_request_not_found")
		missing := w.Decide(t, "approve", w.TlTok, "01a1f625-2aff-792d-ba5e-4ecb47aeda77")
		f.WantForbidden(t, "unknown request", missing, http.StatusNotFound, "permission_request_not_found")
		f.WantForbidden(t, "stranger, unknown request", w.Decide(t, "approve", w.PeerTk, "01a1f625-2aff-792d-ba5e-4ecb47aeda77"), http.StatusNotFound, "permission_request_not_found")
	})
	// ADR 0077: the deactivation itself cancels the leaver's pending requests (cause requester_left), so
	// nothing is left to approve or deny.
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("a requester deactivated meanwhile has the request cancelled: a 409 for approve and deny", func(t *testing.T) {
		e, eTok := w.Exec(t)
		_, id := f.RequestElevation(t, eTok, p.Tasks.WorkItems.Reassign)
		if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+e.MembershipID+"/departures", w.Owner.AccessToken, ports.MarkUserLeftRequest{Reason: "left the company"}); r.Status != http.StatusOK {
			t.Fatalf("deactivate: %d %s", r.Status, r.Body)
		}
		f.WantForbidden(t, "approve for a deactivated requester", w.Decide(t, "approve", w.TlTok, id), http.StatusConflict, "permission_request_not_pending")
		f.WantForbidden(t, "deny for a deactivated requester", w.Decide(t, "deny", w.TlTok, id), http.StatusConflict, "permission_request_not_pending")
	})
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("visibility: the requester and anyone who may deny it; everyone else 404", func(t *testing.T) {
		_, eTok := w.Exec(t)
		_, id := f.RequestElevation(t, eTok, p.Tasks.WorkItems.Reassign)
		for name, tok := range map[string]string{"requester": eTok, "their manager": w.TlTok, "an Administrator": w.AdTok, "the owner": w.Owner.AccessToken} {
			if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/permission-requests/"+id, tok, nil); r.Status != http.StatusOK {
				t.Errorf("%s reads the request: %d %s, want 200", name, r.Status, r.Body)
			}
		}
		for name, tok := range map[string]string{"a peer Team Lead": w.PeerTk, "an unrelated manager": w.MgrTok} {
			r := f.AuthedJSON(t, http.MethodGet, "/api/v1/permission-requests/"+id, tok, nil)
			f.WantForbidden(t, name+" reads the request", r, http.StatusNotFound, "permission_request_not_found")
		}
	})
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("the approver queue lists only what the caller may decide", func(t *testing.T) {
		_, eTok := w.Exec(t)
		_, id := f.RequestElevation(t, eTok, p.Tasks.WorkItems.Reassign)
		queue := func(tok string) []string {
			r := f.AuthedJSON(t, http.MethodGet, "/api/v1/permission-requests?role=approver&page_size=100", tok, nil)
			var out ports.ListPermissionRequestsResponse
			if r.Status != http.StatusOK || json.Unmarshal(r.Body, &out) != nil {
				t.Fatalf("queue: %d %s", r.Status, r.Body)
			}
			ids := make([]string, 0, len(out.Requests))
			for _, q := range out.Requests {
				ids = append(ids, q.ID)
			}
			return ids
		}
		contains := func(list []string, id string) bool {
			for _, x := range list {
				if x == id {
					return true
				}
			}
			return false
		}
		if !contains(queue(w.TlTok), id) {
			t.Error("the manager's queue misses their report's pending request")
		}
		if !contains(queue(w.AdTok), id) {
			t.Error("the Administrator's queue misses a request they may decide")
		}
		for name, tok := range map[string]string{"peer Team Lead": w.PeerTk, "unrelated manager": w.MgrTok, "requester": eTok} {
			if contains(queue(tok), id) {
				t.Errorf("the %s's queue lists a request they would get 403 on", name)
			}
		}
		// everything in a queue is decidable: denying each listed request never answers 403
		if r := w.Decide(t, "deny", w.MgrTok, id); r.Status != http.StatusNotFound {
			t.Errorf("the unrelated manager denies it anyway: %d %s, want 404", r.Status, r.Body)
		}
	})
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("submitting needs identity.meta.request_permission_elevation", func(t *testing.T) {
		_, eTok := w.Exec(t)
		f.GrantOverrides(t, w.Owner.AccessToken, w.Tl.MembershipID, []string{}, []string{p.Meta.RequestPermissionElevation})
		f.EvictStamp(t, w.Tl.PersonID) // the override change rotated the stamp; log in again
		tok := f.LoginToken(t, w.Tl.Email, w.Tl.Password)
		sub, _ := f.RequestElevation(t, tok, p.Crm.Leads.ReadAll)
		f.WantForbidden(t, "submit without the elevation permission", sub, http.StatusForbidden, "forbidden")
		if sub, _ := f.RequestElevation(t, eTok, p.Crm.Leads.ReadAll); sub.Status != http.StatusCreated {
			t.Errorf("a member holding it submits: %d %s", sub.Status, sub.Body)
		}
		// the owner (tenant.admin implies the permission) may submit as well
		if sub, _ := f.RequestElevation(t, w.Owner.AccessToken, p.Crm.Leads.ReadAll); sub.Status != http.StatusCreated {
			t.Errorf("an owner submits: %d %s", sub.Status, sub.Body)
		}
	})
}

// TestHTTP_PermissionRequests_PlatformTenantFollowsRank: in the platform tenant a
// read-only operator (platform.tenants.view) has no approval authority; the
// operator exemption is cross-tenant only.
func TestHTTP_PermissionRequests_PlatformTenantFollowsRank(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	plat := f.RegisterPlatformTenant(t)
	a := f.CreateMember(t, plat, "plat-a")
	b := f.CreateMember(t, plat, "plat-b")
	mint := func(m hosttest.CreatedMember, perms ...string) string {
		session, stamp := identitytest.Session(t, f.Pool, m.PersonID, tenancy.ID(plat.TenantID))
		tok, err := f.Issuer.Issue(jwt.IssueArgs{
			PersonID: m.PersonID, TenantID: plat.TenantID, TenantSlug: tenancy.PlatformSlug, MembershipID: m.MembershipID,
			SecurityStamp: stamp, IsPlatform: true, Permissions: perms,
			FamilyID: session,
		})
		if err != nil {
			t.Fatalf("mint: %v", err)
		}
		return tok
	}
	aTok := mint(a, permission.IdentityPermissions.Meta.RequestPermissionElevation)
	viewOnly := mint(b, permission.IdentityPermissions.Platform.TenantsView)
	_, id := f.RequestElevation(t, aTok, permission.IdentityPermissions.Users.View)
	if id == "" {
		t.Fatal("platform member could not submit")
	}
	f.WantForbidden(t, "read-only operator approves", f.ApproveRequest(t, viewOnly, id), http.StatusNotFound, "permission_request_not_found")
	f.WantForbidden(t, "read-only operator denies", f.AuthedJSON(t, http.MethodPost, "/api/v1/permission-requests/"+id+"/deny", viewOnly,
		ports.DenyPermissionRequestRequest{DecisionReason: "not mine"}), http.StatusNotFound, "permission_request_not_found")
	// the platform tenant's owner (rank 0) decides
	if r := f.ApproveRequest(t, plat.AccessToken, id); r.Status != http.StatusOK {
		t.Errorf("platform owner approves: %d %s", r.Status, r.Body)
	}
}

// Approving a name that is on the requester's REVOKED list is an un-revoke. It
// needs the authority to change their overrides on top of the approval rule, so
// an Administrator who does not hold the name cannot quietly reverse a
// deliberate revocation; an owner (who holds everything) can.
func TestHTTP_PermissionRequests_ApprovingARevokedNameIsAnUnrevoke(t *testing.T) {
	t.Parallel()
	w := hosttest.NewPRHTTP(t)
	f := w.F
	p := permission.IdentityPermissions
	// day-to-day names: an Administrator may approve them without holding them. The
	// Team Lead (the requester's manager) holds Reassign but not Assign.
	assign, reassign := p.Crm.Leads.Assign, p.Tasks.WorkItems.Reassign
	holds := func(e hosttest.CreatedMember, name string) bool {
		f.EvictStamp(t, e.PersonID) // the overrides change rotated the stamp
		claims := hosttest.TokenClaims(t, f.LoginToken(t, e.Email, e.Password))
		perms, _ := claims["permission"].([]any)
		for _, x := range perms {
			if x == name {
				return true
			}
		}
		return false
	}
	setup := func(t *testing.T, revoked string) (hosttest.CreatedMember, string, string) {
		t.Helper()
		e, _ := w.Exec(t)
		f.GrantOverrides(t, w.Owner.AccessToken, e.MembershipID, []string{}, []string{revoked})
		f.EvictStamp(t, e.PersonID)
		eTok := f.LoginToken(t, e.Email, e.Password)
		sub, id := f.RequestElevation(t, eTok, revoked)
		if sub.Status != http.StatusCreated {
			t.Fatalf("submit: %d %s", sub.Status, sub.Body)
		}
		return e, eTok, id
	}
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("an Administrator who does not hold the name cannot un-revoke it", func(t *testing.T) {
		e, eTok, id := setup(t, assign)
		r := w.Decide(t, "approve", w.AdTok, id)
		f.WantForbidden(t, "admin approves a name an admin revoked", r, http.StatusForbidden, "grant_exceeds_authority")
		got := f.AuthedJSON(t, http.MethodGet, "/api/v1/permission-requests/"+id, eTok, nil)
		var dto ports.PermissionRequestDto
		if err := json.Unmarshal(got.Body, &dto); err != nil || dto.State != "pending" {
			t.Errorf("the refused approval left the request: %d %s, want pending", got.Status, got.Body)
		}
		if holds(e, assign) {
			t.Error("the refused approval un-revoked the permission")
		}
	})
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("the owner can: the revoke is gone", func(t *testing.T) {
		e, _, id := setup(t, assign)
		if r := w.Decide(t, "approve", w.Owner.AccessToken, id); r.Status != http.StatusOK {
			t.Fatalf("owner approves the un-revoke: %d %s, want 200", r.Status, r.Body)
		}
		if !holds(e, assign) {
			t.Error("the owner's approval did not restore the permission")
		}
	})
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("a manager who holds the name cannot un-revoke it (an explicit revoke needs the Admin tier)", func(t *testing.T) {
		e, eTok, id := setup(t, reassign)
		r := w.Decide(t, "approve", w.TlTok, id)
		f.WantForbidden(t, "the requester's manager (who holds "+reassign+") approves", r, http.StatusForbidden, "grant_exceeds_authority")
		got := f.AuthedJSON(t, http.MethodGet, "/api/v1/permission-requests/"+id, eTok, nil)
		var dto ports.PermissionRequestDto
		if err := json.Unmarshal(got.Body, &dto); err != nil || dto.State != "pending" {
			t.Errorf("the refused approval left the request: %d %s, want pending", got.Status, got.Body)
		}
		if holds(e, reassign) {
			t.Error("the refused approval un-revoked the permission")
		}
	})
	// arch-test:serial — subtests share one fixture and one tenant.
	t.Run("the overrides route has the same rule: a manager cannot lift a revoke either", func(t *testing.T) {
		e, _ := w.Exec(t)
		f.GrantOverrides(t, w.Owner.AccessToken, e.MembershipID, []string{}, []string{reassign})
		f.GrantOverrides(t, w.Owner.AccessToken, w.Mgr.MembershipID, []string{p.Users.UpdatePermissions, reassign}, nil)
		f.EvictStamp(t, w.Mgr.PersonID)
		mTok := f.LoginToken(t, w.Mgr.Email, w.Mgr.Password)
		r := f.AuthedJSON(t, http.MethodPatch, "/api/v1/users/"+e.MembershipID+"/permission-overrides", mTok,
			ports.ReplaceUserPermissionOverridesRequest{Granted: []string{}, Revoked: []string{}})
		f.WantForbidden(t, "manager lifts a revoke", r, http.StatusForbidden, "grant_exceeds_authority")
		// The Administrator tier and above may.
		if r := f.AuthedJSON(t, http.MethodPatch, "/api/v1/users/"+e.MembershipID+"/permission-overrides", w.Owner.AccessToken,
			ports.ReplaceUserPermissionOverridesRequest{Granted: []string{}, Revoked: []string{}}); r.Status != http.StatusOK {
			t.Errorf("owner lifts the revoke: %d %s, want 200", r.Status, r.Body)
		}
	})
}
