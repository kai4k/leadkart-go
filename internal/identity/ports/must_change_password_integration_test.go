//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

// Plan D8 (ADR 0053 deferred work #1) — the API enforces must_change_password.
// A person provisioned with a temporary credential (RegisterTenant's admin, a
// member created with POST /users) gets a token carrying the flag; that token
// reaches change-password and the caller's own capabilities and nothing else,
// until the password is changed. The front-end used to enforce this with a
// cookie the client could drop.

package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func TestHTTP_MustChangePassword_BlocksEveryRouteUntilThePasswordIsChanged(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	reg := f.RegisterOnly(t, "mcp") // the admin holds the temporary credential
	login := f.RawLogin(t, reg.Email, reg.Password)
	if !login.MustChangePassword {
		t.Fatal("login must report must_change_password for a temporary credential")
	}
	claims, err := f.Issuer.Verify(login.AccessToken)
	if err != nil || !claims.MustChangePassword {
		t.Fatalf("the access token must carry the claim: %v %+v", err, claims)
	}

	// Blocked: an identity read, another module's read, an authority command, a platform route.
	f.RequirePasswordChangeRequired(t, "identity read", http.MethodGet, "/api/v1/users", login.AccessToken, nil)
	f.RequirePasswordChangeRequired(t, "another module", http.MethodGet, "/api/v1/inventory/products", login.AccessToken, nil)
	f.RequirePasswordChangeRequired(t, "authority command", http.MethodPost, "/api/v1/users/"+reg.MembershipID+"/roles", login.AccessToken,
		ports.AssignUserRoleRequest{RoleID: "0190a000-0000-7000-8000-0000000000cc"})
	f.RequirePasswordChangeRequired(t, "self-service", http.MethodGet, "/api/v1/auth/sessions", login.AccessToken, nil)

	// Allowlisted: the caller's own capabilities, which report the flag.
	caps := f.AuthedJSON(t, http.MethodGet, "/api/v1/auth/me/capabilities", login.AccessToken, nil)
	var cd ports.CapabilitiesDto
	if err := json.Unmarshal(caps.Body, &cd); err != nil || caps.Status != http.StatusOK || !cd.MustChangePassword {
		t.Fatalf("capabilities: %d %s (must be 200 with must_change_password=true)", caps.Status, caps.Body)
	}
	// The forced-change screen shows the rules that bind the new password: the
	// caller's own tenant's policy (here the system default).
	if want := (ports.PasswordRulesDto{MinLength: 8, MaxLength: 1024, RequiresUppercase: true, RequiresLowercase: true, RequiresDigit: true, RequiresSymbol: true}); cd.PasswordPolicy != want {
		t.Fatalf("capabilities.password_policy = %+v, want %+v", cd.PasswordPolicy, want)
	}

	// Refresh keeps the flag: in the response and in the new token.
	ref := f.PostJSON(t, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: login.RefreshToken})
	var rr ports.LoginResponse
	if err := json.Unmarshal(ref.Body, &rr); err != nil || ref.Status != http.StatusOK {
		t.Fatalf("refresh: %d %s", ref.Status, ref.Body)
	}
	if !rr.MustChangePassword {
		t.Fatalf("refresh must carry must_change_password forward: %s", ref.Body)
	}
	if c, err := f.Issuer.Verify(rr.AccessToken); err != nil || !c.MustChangePassword {
		t.Fatalf("the refreshed token must carry the claim: %v", err)
	}
	f.RequirePasswordChangeRequired(t, "after refresh", http.MethodGet, "/api/v1/users", rr.AccessToken, nil)

	// Change password: the allowlisted way out. The old token dies (stamp rotated).
	newPw := "Rotated-Pass-2026!mcp"
	if cp := f.AuthedJSON(t, http.MethodPost, "/api/v1/auth/change-password", rr.AccessToken,
		ports.ChangePasswordRequest{CurrentPassword: reg.Password, NewPassword: newPw}); cp.Status != http.StatusNoContent {
		t.Fatalf("change-password: %d %s", cp.Status, cp.Body)
	}
	f.EvictStamp(t, reg.PersonID)
	old := f.AuthedJSON(t, http.MethodGet, "/api/v1/users", rr.AccessToken, nil)
	if old.Status != http.StatusUnauthorized || hosttest.ErrCodeOf(old) != "stale_token" {
		t.Fatalf("the flagged token after the change: %d %s; want 401 stale_token", old.Status, old.Body)
	}

	// A fresh login has no flag and works everywhere.
	fresh := f.RawLogin(t, reg.Email, newPw)
	if fresh.MustChangePassword {
		t.Fatal("login after the change must not report the flag")
	}
	if c, err := f.Issuer.Verify(fresh.AccessToken); err != nil || c.MustChangePassword {
		t.Fatalf("the post-change token must not carry the claim: %v", err)
	}
	for _, path := range []string{"/api/v1/users", "/api/v1/inventory/products", "/api/v1/auth/sessions"} {
		if r := f.AuthedJSON(t, http.MethodGet, path, fresh.AccessToken, nil); r.Status != http.StatusOK {
			t.Errorf("after the change GET %s: %d %s", path, r.Status, r.Body)
		}
	}
	// And so does refresh from the fresh session.
	ref = f.PostJSON(t, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: fresh.RefreshToken})
	if err := json.Unmarshal(ref.Body, &rr); err != nil || ref.Status != http.StatusOK || rr.MustChangePassword {
		t.Fatalf("refresh after the change: %d %s; want 200 without the flag", ref.Status, ref.Body)
	}
}

// A member created by an admin holds a temporary credential too; the owner's own
// token is not affected by the member's flag.
func TestHTTP_MustChangePassword_AdminCreatedMemberIsFlaggedUntilItChangesIt(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "mcpm")
	m := f.CreateMember(t, owner, "invitee")

	login := f.RawLogin(t, m.Email, m.Password)
	if !login.MustChangePassword {
		t.Fatalf("an admin-created member must be flagged: %+v", login)
	}
	f.RequirePasswordChangeRequired(t, "member", http.MethodGet, "/api/v1/users", login.AccessToken, nil)
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/users", owner.AccessToken, nil); r.Status != http.StatusOK {
		t.Fatalf("the owner's token must not be affected by the member's flag: %d %s", r.Status, r.Body)
	}
	if cp := f.AuthedJSON(t, http.MethodPost, "/api/v1/auth/change-password", login.AccessToken,
		ports.ChangePasswordRequest{CurrentPassword: m.Password, NewPassword: "Member-Rotated-2026!x"}); cp.Status != http.StatusNoContent {
		t.Fatalf("change-password: %d %s", cp.Status, cp.Body)
	}
}

// The flag belongs to the person behind the token. An operator impersonating a
// tenant whose admin is still flagged is not blocked by the TENANT user's flag
// (the impersonation token is minted from the operator and never carries it); an
// operator who is flagged themselves cannot open a session at all.
func TestHTTP_MustChangePassword_ImpersonationFollowsTheOperatorNotTheTenantUser(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	target := f.RegisterOnly(t, "mcpimp") // the tenant admin is still flagged
	platformTok := f.MintPlatformToken(t, "")
	sess := f.AuthedJSON(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", platformTok,
		ports.CreateImpersonationSessionRequest{TargetTenantID: target.TenantID, Reason: "ticket 4711 forced change http", DurationMinutes: 30})
	if sess.Status != http.StatusCreated {
		t.Fatalf("create session: %d %s", sess.Status, sess.Body)
	}
	var out ports.CreateImpersonationSessionResponse
	if err := json.Unmarshal(sess.Body, &out); err != nil {
		t.Fatal(err)
	}
	if c, err := f.Issuer.Verify(out.AccessToken); err != nil || c.MustChangePassword {
		t.Fatalf("the impersonation token must not carry the flag: %v", err)
	}
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/users", out.AccessToken, nil); r.Status != http.StatusOK {
		t.Fatalf("impersonation on a tenant with a flagged admin: %d %s; want 200", r.Status, r.Body)
	}

	// A flagged operator token is blocked like any other, platform routes included.
	flaggedOp, err := f.Issuer.Verify(platformTok)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := f.Issuer.Issue(jwt.IssueArgs{
		PersonID: flaggedOp.Subject, TenantID: flaggedOp.TenantID, TenantSlug: flaggedOp.TenantSlug, MembershipID: flaggedOp.MembershipID,
		SecurityStamp: flaggedOp.SecurityStamp, IsPlatform: true, Permissions: flaggedOp.Permissions, MustChangePassword: true,
		FamilyID: flaggedOp.FamilyID,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.RequirePasswordChangeRequired(t, "flagged operator", http.MethodPost, "/api/v1/platform/impersonation/sessions", tok,
		ports.CreateImpersonationSessionRequest{TargetTenantID: target.TenantID, Reason: "ticket 4712 flagged operator", DurationMinutes: 30})
}
