//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context().
//
// arch-test:no-synctest — the idle lifetime is measured on the injected clock (a
// frozen, manually advanced instant); the requests cross HTTP and Postgres.

// Final fix round, commit 2: the members of a suspended company cannot sign in or
// refresh, suspending ends their live sessions, reactivation restores sign-in, the
// first admin of a freshly registered (active) company signs in, an operator
// acting into the suspended tenant keeps working, and an idle session ends.
package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// Registration -> first login. Owner ruling 2026-11-21 ("If a Company is not Active no
// one can login from that org.") plus the controller default (ADR 0069): a company an
// operator registers is created ACTIVE, so its first admin signs in and refreshes.
// Activating an already-active company is a harmless no-op: 204, nothing changes.
func TestHTTP_RegisteredTenant_IsActive_FirstAdminSignsInAndRefreshes(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "actfirst")
	if got := f.TenantStatusOf(t, owner.TenantID); got != "active" {
		t.Fatalf("a newly registered tenant is %q, want active", got)
	}
	if owner.AccessToken == "" {
		t.Fatal("the first admin of a registered tenant got no session")
	}
	if st, _ := f.MustRefresh(t, owner.RefreshToken); st != http.StatusOK {
		t.Fatalf("registered tenant refresh: %d, want 200", st)
	}
	activatedAt := pgconv.TimePtrFromPg(f.TenantOf(t, owner.TenantID).ActivatedAt)
	if activatedAt == nil {
		t.Fatal("activated_at is NULL, want it stamped at registration")
	}
	f.ActivateTenantHTTP(t, owner.TenantID) // 204, as for any activation
	again := pgconv.TimePtrFromPg(f.TenantOf(t, owner.TenantID).ActivatedAt)
	if again == nil || !again.Equal(*activatedAt) {
		t.Fatalf("activating an active tenant changed activated_at: %v -> %v", activatedAt, again)
	}
	if got := f.TenantStatusOf(t, owner.TenantID); got != "active" {
		t.Fatalf("status %q after activating an active tenant, want active", got)
	}
}

// A tenant that is not active for any reason other than suspension (pending: a future
// self-signup) answers 403 tenant_not_active after the password check, and refresh
// answers 401 refresh_rejected / tenant_not_active with the family revoked as
// tenant_not_active. A wrong password stays the ordinary 401. Operators acting into
// the tenant keep working: activating it brings the members back.
func TestHTTP_PendingTenant_MembersCannotSignInOrRefresh_ActivationBringsThemBack(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "notactco")
	m := f.CreateMember(t, owner, "notactm")
	pair := f.LoginPair(t, m.Email, m.Password)
	su := f.MintPlatformTokenWith(t, nil, true)

	// pending (what a future self-signup would create).
	if err := identitytest.ForceTenantStatus(t.Context(), t, f.Pool, tenancy.ID(owner.TenantID), "pending", true); err != nil {
		t.Fatalf("force pending: %v", err)
	}
	if got := f.TenantStatusOf(t, owner.TenantID); got != "pending" {
		t.Fatalf("status %q, want pending", got)
	}

	before := f.FamilyCount(t, m.PersonID)
	r := f.PostJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: m.Email, Password: m.Password, DeviceLabel: "d"})
	if r.Status != http.StatusForbidden || hosttest.DecodeError(t, r.Body).Error != ports.ErrCodeTenantNotActive {
		t.Fatalf("pending login: %d %s, want 403 tenant_not_active", r.Status, r.Body)
	}
	if got := f.FamilyCount(t, m.PersonID); got != before {
		t.Fatalf("families %d -> %d: a refused login must not open one", before, got)
	}
	// The refused right password above opened no session, so it counted like a wrong one
	// (review RG1-C1 ruling: no reset unless a session is issued); the unknown address is
	// compared at the same point of its own countdown (its second attempt).
	wrong := f.PostJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: m.Email, Password: "Wrong-Pass-2026!zzzzz", DeviceLabel: "d"})
	nobody := "nobody-" + ids.NewV7().String()[24:] + "@http.test"
	f.PostJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: nobody, Password: "Wrong-Pass-2026!zzzzz", DeviceLabel: "d"})
	unknown := f.PostJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: nobody, Password: "Wrong-Pass-2026!zzzzz", DeviceLabel: "d"})
	if wrong.Status != http.StatusUnauthorized || hosttest.SurfaceOf(wrong) != hosttest.SurfaceOf(unknown) {
		t.Fatalf("wrong password for a pending member %+v differs from unknown email %+v: the status leaks", hosttest.SurfaceOf(wrong), hosttest.SurfaceOf(unknown))
	}

	rr := f.PostJSON(t, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: pair.RefreshToken})
	e := hosttest.DecodeError(t, rr.Body)
	if rr.Status != http.StatusUnauthorized || e.Error != ports.ErrCodeRefreshRejected || e.Reason != ports.RefreshReasonTenantNotActive {
		t.Fatalf("pending refresh: %d %s, want 401 refresh_rejected / tenant_not_active", rr.Status, rr.Body)
	}
	if got := f.RevokeReasonOf(t, pair.RefreshToken); got != "tenant_not_active" {
		t.Fatalf("family revoke reason %q, want tenant_not_active", got)
	}

	// An operator acting into the tenant keeps working (that is how it is activated).
	if lr := f.DoWithHeaders(t, http.MethodGet, "/api/v1/users", su, nil, hosttest.ScopeHdr(owner.TenantID)); lr.Status != http.StatusOK {
		t.Fatalf("operator read into the pending tenant: %d %s, want 200", lr.Status, lr.Body)
	}
	f.ActivateTenantHTTP(t, owner.TenantID)
	if lr := f.PostJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: m.Email, Password: m.Password, DeviceLabel: "back"}); lr.Status != http.StatusOK {
		t.Fatalf("login after activation: %d %s, want 200", lr.Status, lr.Body)
	}
	if rr := f.PostJSON(t, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: pair.RefreshToken}); rr.Status != http.StatusUnauthorized {
		t.Fatalf("the revoked pre-activation session came back: %d %s", rr.Status, rr.Body)
	}
}

// Without the outbox cascade the request paths must refuse on their own: login
// answers tenant_suspended after the password check; refresh answers
// refresh_rejected with reason tenant_suspended and revokes the family.
func TestHTTP_SuspendedTenant_RequestPathsRefuseOnTheirOwn_AndReactivationRestores(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "suspco")
	m := f.CreateMember(t, owner, "suspmember")
	pair := f.LoginPair(t, m.Email, m.Password) // a session that exists BEFORE the suspension

	f.SuspendTenantHTTP(t, owner.TenantID)
	if got := f.TenantStatusOf(t, owner.TenantID); got != "suspended" {
		t.Fatalf("tenant status %q after suspend", got)
	}

	// Right password: 403 tenant_suspended, and no family is opened.
	before := f.FamilyCount(t, m.PersonID)
	r := f.PostJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: m.Email, Password: m.Password, DeviceLabel: "d"})
	if r.Status != http.StatusForbidden || hosttest.DecodeError(t, r.Body).Error != ports.ErrCodeTenantSuspended {
		t.Fatalf("suspended login: %d %s, want 403 tenant_suspended", r.Status, r.Body)
	}
	if got := f.FamilyCount(t, m.PersonID); got != before {
		t.Fatalf("families %d -> %d: a refused login must not open one", before, got)
	}

	// Wrong password, and an unknown email: the ordinary 401, byte-identical to each
	// other (the distinct answer exists only after the password was verified). The refused
	// right password above counted like a wrong one (review RG1-C1 ruling), so the unknown
	// address is compared at the same point of its own countdown (its second attempt).
	wrong := f.PostJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: m.Email, Password: "Wrong-Pass-2026!zzzzz", DeviceLabel: "d"})
	nobody := "nobody-" + ids.NewV7().String()[24:] + "@http.test"
	f.PostJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: nobody, Password: "Wrong-Pass-2026!zzzzz", DeviceLabel: "d"})
	unknown := f.PostJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: nobody, Password: "Wrong-Pass-2026!zzzzz", DeviceLabel: "d"})
	if wrong.Status != http.StatusUnauthorized || hosttest.DecodeError(t, wrong.Body).Error != ports.ErrCodeInvalidCredentials {
		t.Fatalf("wrong password for a suspended tenant's member: %d %s, want 401 invalid_credentials", wrong.Status, wrong.Body)
	}
	if hosttest.SurfaceOf(wrong) != hosttest.SurfaceOf(unknown) {
		t.Fatalf("wrong password %+v differs from unknown email %+v: the suspension leaks", hosttest.SurfaceOf(wrong), hosttest.SurfaceOf(unknown))
	}

	// Refresh with the pre-suspension session: 401 refresh_rejected / tenant_suspended.
	rr := f.PostJSON(t, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: pair.RefreshToken})
	e := hosttest.DecodeError(t, rr.Body)
	if rr.Status != http.StatusUnauthorized || e.Error != ports.ErrCodeRefreshRejected || e.Reason != ports.RefreshReasonTenantSuspended {
		t.Fatalf("suspended refresh: %d %s, want 401 refresh_rejected / tenant_suspended", rr.Status, rr.Body)
	}
	if got := f.RevokeReasonOf(t, pair.RefreshToken); got != "tenant_suspended" {
		t.Fatalf("family revoke reason %q, want tenant_suspended", got)
	}

	// An operator acting INTO the suspended tenant keeps working: reads honour the
	// header, and the lifecycle (path-tenant) routes reactivate it.
	su := f.MintPlatformTokenWith(t, nil, true)
	if lr := f.DoWithHeaders(t, http.MethodGet, "/api/v1/users", su, nil, hosttest.ScopeHdr(owner.TenantID)); lr.Status != http.StatusOK {
		t.Fatalf("operator read into the suspended tenant: %d %s, want 200", lr.Status, lr.Body)
	}
	f.ActivateTenantHTTP(t, owner.TenantID)

	// Reactivated: sign-in works again with the same password; the old family stays dead.
	if lr := f.PostJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: m.Email, Password: m.Password, DeviceLabel: "back"}); lr.Status != http.StatusOK {
		t.Fatalf("login after reactivation: %d %s, want 200", lr.Status, lr.Body)
	}
	if rr := f.PostJSON(t, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: pair.RefreshToken}); rr.Status != http.StatusUnauthorized {
		t.Fatalf("the revoked pre-suspension session came back: %d %s", rr.Status, rr.Body)
	}
}

// With the cascade running (as the worker does): suspending ends every live session
// of the tenant's members, and ONLY that tenant's.
func TestHTTP_SuspendedTenant_CascadeRevokesLiveSessions(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureWithCascade(t, func() time.Time { return time.Now().UTC() })
	owner := f.RegisterAndLogin(t, "cascadeco")
	other := f.RegisterAndLogin(t, "cascadeot")
	m := f.CreateMember(t, owner, "cascadem")
	f.LoginPair(t, m.Email, m.Password)
	if f.ActiveFamiliesOfTenant(t, owner.TenantID) < 2 {
		t.Fatalf("setup: want at least 2 live sessions, have %d", f.ActiveFamiliesOfTenant(t, owner.TenantID))
	}

	live := identitytest.ActiveFamilies(t.Context(), t, f.Pool, tenancy.ID(owner.TenantID))
	f.SuspendTenantHTTP(t, owner.TenantID)

	deadline := time.Now().Add(15 * time.Second)
	for f.ActiveFamiliesOfTenant(t, owner.TenantID) != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("%d live sessions of the suspended tenant after 15 s: the cascade did not run", f.ActiveFamiliesOfTenant(t, owner.TenantID))
		}
		time.Sleep(100 * time.Millisecond) // arch-test:wait-justified — poll interval inside a deadline-bounded loop awaiting the async tenant-suspension cascade (forwarder→router→subscriber)
	}
	if reasons := identitytest.CountRevokedAs(t.Context(), t, f.Pool, live, "tenant_suspended"); reasons != len(live) {
		t.Fatalf("%d families revoked as tenant_suspended, want exactly the %d that were live", reasons, len(live))
	}
	if f.ActiveFamiliesOfTenant(t, other.TenantID) == 0 {
		t.Fatal("another tenant's sessions were revoked")
	}
	if st, _ := f.MustRefresh(t, other.RefreshToken); st != http.StatusOK {
		t.Fatalf("another tenant's refresh after the suspension: %d, want 200", st)
	}
}

// Idle timeout over HTTP, on the injected clock (Refresh.SlidingTTL = 2h here): a
// session refreshed inside the idle lifetime lives on; one left idle ends with
// session_expired and the family is revoked as idle_timeout.
func TestHTTP_Refresh_IdleTimeoutEndsAnUnusedSession(t *testing.T) {
	t.Parallel()
	clock := hosttest.NewGraceClock()
	const idle = 2 * time.Hour
	f := hosttest.NewHTTPFixtureIdle(t, clock.Now, false, 0, idle)
	tn := f.RegisterAndLogin(t, "idleto")

	tok := tn.RefreshToken
	for i := 0; i < 5; i++ { // five refreshes 90 minutes apart: far beyond one idle lifetime in total
		clock.Advance(90 * time.Minute)
		st, lr := f.MustRefresh(t, tok)
		if st != http.StatusOK {
			t.Fatalf("refresh %d inside the idle lifetime: %d", i+1, st)
		}
		tok = lr.RefreshToken
	}

	clock.Advance(idle + time.Second) // idle for longer than the idle lifetime
	r := f.PostJSON(t, "/api/v1/auth/refresh", ports.RefreshRequest{RefreshToken: tok})
	e := hosttest.DecodeError(t, r.Body)
	if r.Status != http.StatusUnauthorized || e.Error != ports.ErrCodeRefreshRejected || e.Reason != ports.RefreshReasonSessionExpired {
		t.Fatalf("idle past the lifetime: %d %s, want 401 refresh_rejected / session_expired", r.Status, r.Body)
	}
	if got := f.RevokeReasonOf(t, tok); got != "idle_timeout" {
		t.Fatalf("revoke reason %q, want idle_timeout", got)
	}
}

// Review G2b M3: an impersonation session writes with tenant-admin authority, so it is
// refused into a suspended company (409 tenant_not_active), like an operator's
// X-Tenant-Id write; reactivating the company opens the way again.
func TestHTTP_Impersonation_RefusesASuspendedCompany(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "impsuspended")
	f.SuspendTenantHTTP(t, owner.TenantID)

	p := permission.IdentityPermissions
	operatorTok := hosttest.MintOperatorJWTExact(t, f, "", []string{p.Platform.ImpersonationManage, p.Platform.TenantsView}, false)
	open := func() hosttest.HttpResp {
		return f.AuthedJSON(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", operatorTok,
			ports.CreateImpersonationSessionRequest{TargetTenantID: owner.TenantID, Reason: "ticket 4712 suspended company", DurationMinutes: 30})
	}
	if r := open(); r.Status != http.StatusConflict || hosttest.ErrCodeOf(r) != "tenant_not_active" {
		t.Fatalf("session into a suspended company: %d %s, want 409 tenant_not_active", r.Status, r.Body)
	}
	f.ActivateTenantHTTP(t, owner.TenantID)
	if r := open(); r.Status != http.StatusCreated {
		t.Fatalf("session into the reactivated company: %d %s, want 201", r.Status, r.Body)
	}
}

// Review G2c N1: a session opened BEFORE the company was suspended cannot write once it is
// suspended (409 tenant_not_active on every non-read method); reads still work, so the
// operator can see what happened, and reactivating the company opens the writes again.
func TestHTTP_Impersonation_ASessionOpenedBeforeTheSuspensionCannotWrite(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "impprior")
	p := permission.IdentityPermissions
	opTok := hosttest.MintOperatorJWTExact(t, f, "", []string{p.Platform.ImpersonationManage, p.Platform.TenantsView}, false)
	sess := f.AuthedJSON(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", opTok,
		ports.CreateImpersonationSessionRequest{TargetTenantID: owner.TenantID, Reason: "ticket 4713 before the suspension", DurationMinutes: 30})
	if sess.Status != http.StatusCreated {
		t.Fatalf("create session: %d %s", sess.Status, sess.Body)
	}
	var out ports.CreateImpersonationSessionResponse
	if err := json.Unmarshal(sess.Body, &out); err != nil {
		t.Fatalf("decode session: %v", err)
	}
	member := f.CreateMember(t, owner, "impprior")
	salesExec := f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive)
	assign := func() hosttest.HttpResp {
		return f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+member.MembershipID+"/roles", out.AccessToken, ports.AssignUserRoleRequest{RoleID: salesExec})
	}

	f.SuspendTenantHTTP(t, owner.TenantID)
	if r := assign(); r.Status != http.StatusConflict || hosttest.ErrCodeOf(r) != "tenant_not_active" {
		t.Fatalf("write on a session opened before the suspension: %d %s, want 409 tenant_not_active", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/roles", out.AccessToken, nil); r.Status != http.StatusOK {
		t.Fatalf("read on the same session: %d %s, want 200", r.Status, r.Body)
	}

	f.ActivateTenantHTTP(t, owner.TenantID)
	if r := assign(); r.Status != http.StatusOK {
		t.Fatalf("write after the company is reactivated: %d %s, want 200", r.Status, r.Body)
	}
}
