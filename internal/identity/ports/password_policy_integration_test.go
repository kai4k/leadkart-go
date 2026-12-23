//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); no goroutines.
//
// arch-test:no-synctest — HTTP round trips and Postgres; no time-dependent logic
// beyond the fixed injected clock.

package ports_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/faketest"
	"github.com/leadkart/leadkart-go/internal/common/obs"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

var weakRules = []string{"min_length", "requires_uppercase", "requires_digit", "requires_symbol"}

func TestHTTP_PasswordPolicy_EnforcedOnCreateUser(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	fk := faketest.New(t)
	owner := f.RegisterAndLogin(t, "pwpol")
	req := ports.CreateUserRequest{Email: fk.Email("weak"), Password: hosttest.WeakPw, FirstName: "W", LastName: "K"}
	f.RequirePolicyViolation(t, f.AuthedJSON(t, http.MethodPost, "/api/v1/users", owner.AccessToken, req), "password", weakRules)

	// Nothing was created: the same address is free for a compliant temporary password.
	req.Password = hosttest.StrongPw
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users", owner.AccessToken, req); r.Status != http.StatusCreated {
		t.Fatalf("compliant create: %d %s", r.Status, r.Body)
	}
}

func TestHTTP_PasswordPolicy_CreateUserUsesTheTargetTenantsPolicy(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	fk := faketest.New(t)
	lenient := f.RegisterAndLogin(t, "pwlen")
	strict := f.RegisterAndLogin(t, "pwstr")
	f.SetPolicy(t, lenient, 8, false)

	// The same password: accepted where the policy is length-only, refused where it is the
	// default (owner ruling 2026-11-21: 8 characters are long enough for the default now,
	// so only the missing classes refuse it).
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users", lenient.AccessToken,
		ports.CreateUserRequest{Email: fk.Email("len"), Password: hosttest.LenientPw, FirstName: "L", LastName: "N"}); r.Status != http.StatusCreated {
		t.Fatalf("lenient tenant: %d %s", r.Status, r.Body)
	}
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users", strict.AccessToken,
		ports.CreateUserRequest{Email: fk.Email("str"), Password: hosttest.LenientPw, FirstName: "S", LastName: "T"})
	f.RequirePolicyViolation(t, r, "password", []string{"requires_uppercase", "requires_digit", "requires_symbol"})
}

func TestHTTP_PasswordPolicy_ChangePassword(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "pwchg")

	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/auth/change-password", owner.AccessToken,
		ports.ChangePasswordRequest{CurrentPassword: owner.Password, NewPassword: hosttest.WeakPw})
	f.RequirePolicyViolation(t, r, "new_password", weakRules)
	// Nothing changed: the session and the old password both still work.
	if s := f.AuthedJSON(t, http.MethodGet, "/api/v1/auth/sessions", owner.AccessToken, nil); s.Status != http.StatusOK {
		t.Fatalf("a refused change must leave the session alone: %d %s", s.Status, s.Body)
	}
	// The old password still signs in; one device per login, that sign-in is now the
	// owner's one session, so the rest of the test uses its token.
	owner.AccessToken = f.LoginPair(t, owner.Email, owner.Password).AccessToken

	// A password far over the size bound is refused the same way, by the bound alone.
	r = f.AuthedJSON(t, http.MethodPost, "/api/v1/auth/change-password", owner.AccessToken,
		ports.ChangePasswordRequest{CurrentPassword: owner.Password, NewPassword: strings.Repeat("Ab1!", 600)})
	f.RequirePolicyViolation(t, r, "new_password", []string{"max_length"})

	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/auth/change-password", owner.AccessToken,
		ports.ChangePasswordRequest{CurrentPassword: owner.Password, NewPassword: hosttest.StrongPw + "x"}); r.Status != http.StatusNoContent {
		t.Fatalf("compliant change: %d %s", r.Status, r.Body)
	}
}

// The breached and common password block runs at every password set, the
// administrator-chosen temporary password included (ADR 0068 D13 addendum): a
// composition-passing common password is 422 password_breached and nobody is created.
func TestHTTP_PasswordPolicy_ACommonTemporaryPasswordIsRefused(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	fk := faketest.New(t)
	sprayable := fk.Email("sprayable")
	owner := f.RegisterAndLogin(t, "pwbreach")
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users", owner.AccessToken,
		ports.CreateUserRequest{Email: sprayable, Password: "Pharma@123", FirstName: "S", LastName: "P"})
	if r.Status != http.StatusUnprocessableEntity || hosttest.ErrCodeOf(r) != "password_breached" {
		t.Fatalf("create with Pharma@123: %d %s; want 422 password_breached", r.Status, r.Body)
	}
	if lr := f.PostJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: sprayable, Password: "Pharma@123", DeviceLabel: "http"}); lr.Status != http.StatusUnauthorized {
		t.Fatalf("the refused member signs in: %d %s; want 401 (never created)", lr.Status, lr.Body)
	}
}

// A weakened policy does not lock anyone out; a strengthened one applies at the
// next password set, not at login.
func TestHTTP_PasswordPolicy_ChangesApplyAtTheNextPasswordSet(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	fk := faketest.New(t)
	drift := fk.Email("drift")
	owner := f.RegisterAndLogin(t, "pwdrift")
	f.SetPolicy(t, owner, 8, false)
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users", owner.AccessToken,
		ports.CreateUserRequest{Email: drift, Password: hosttest.LenientPw, FirstName: "D", LastName: "R"}); r.Status != http.StatusCreated {
		t.Fatalf("create under the lenient policy: %d %s", r.Status, r.Body)
	}

	// Strengthen to a stored 12 (a tenant that explicitly carries 12 stays at 12 although the
	// default is 8 now): the member's existing weak password still signs in.
	f.SetPolicy(t, owner, 12, true)
	pair := f.LoginPair(t, drift, hosttest.LenientPw)

	// The next password they set is held to the stronger policy.
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/auth/change-password", pair.AccessToken,
		ports.ChangePasswordRequest{CurrentPassword: hosttest.LenientPw, NewPassword: "abcdefgh12"})
	f.RequirePolicyViolation(t, r, "new_password", []string{"min_length", "requires_uppercase", "requires_symbol"})
}

// A2: GET /auth/me/capabilities carries the policy of the caller's OWN tenant: the
// system default until the tenant sets one, read fresh (a change shows on the next
// call, not after a cache window), per tenant, and never an operator's acted-on
// scope.
func TestHTTP_PasswordPolicy_CapabilitiesReportsTheCallersOwnTenantsPolicy(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	lenient := f.RegisterAndLogin(t, "pwcl")
	strict := f.RegisterAndLogin(t, "pwcs")
	def := ports.PasswordRulesDto{MinLength: 8, MaxLength: 1024, RequiresUppercase: true, RequiresLowercase: true, RequiresDigit: true, RequiresSymbol: true}

	if got := f.CapabilitiesPolicy(t, lenient.AccessToken, nil); got != def {
		t.Fatalf("default policy = %+v, want %+v", got, def)
	}
	f.SetPolicy(t, lenient, 8, false)
	wantLenient := ports.PasswordRulesDto{MinLength: 8, MaxLength: 1024}
	if got := f.CapabilitiesPolicy(t, lenient.AccessToken, nil); got != wantLenient {
		t.Fatalf("policy right after the change = %+v, want %+v (read fresh, not from the capabilities cache)", got, wantLenient)
	}
	if got := f.CapabilitiesPolicy(t, strict.AccessToken, nil); got != def {
		t.Fatalf("another tenant's policy = %+v, want the default", got)
	}
	// A header naming another tenant changes nothing for a tenant member (and the
	// route ignores it for everyone: self-service identity is never scoped).
	if got := f.CapabilitiesPolicy(t, strict.AccessToken, map[string]string{"X-Tenant-Id": lenient.TenantID}); got != def {
		t.Fatalf("with X-Tenant-Id naming another tenant = %+v, want the caller's own (default)", got)
	}
	// The rules are the ones change-password enforces: a password that meets exactly
	// the reported length-only rules is accepted for the lenient tenant (one that is not
	// a repeat or a sequence, which the breach list refuses whatever the policy).
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/auth/change-password", lenient.AccessToken,
		ports.ChangePasswordRequest{CurrentPassword: lenient.Password, NewPassword: hosttest.LenientPw[:wantLenient.MinLength]}); r.Status >= 400 {
		t.Fatalf("change-password with a password that meets the reported rules = %d %s", r.Status, r.Body)
	}
}

// An operator acting in a tenant through X-Tenant-Id still reads the policy of its OWN
// tenant (the token's), not the acted-on tenant's: the rules bind the person who is
// setting a password, which is the operator.
func TestHTTP_PasswordPolicy_CapabilitiesIgnoresAnOperatorsActedOnScope(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	target := f.RegisterAndLogin(t, "pwop")
	f.SetPolicy(t, target, 10, false)
	operator := f.MintPlatformTokenWith(t, nil, true)

	got := f.CapabilitiesPolicy(t, operator, map[string]string{"X-Tenant-Id": target.TenantID})
	if got.MinLength == 10 || got.RequiresUppercase == false {
		t.Fatalf("an operator acting in a lenient tenant was shown that tenant's rules: %+v", got)
	}
}

// Item 4: the backlog probes a dead worker shows up in run against the real schema: the
// outbox age is the age of the oldest unacked row (0 when none), the phantom count is
// the table's rows. (The staleness arithmetic is the SQL; the outbox table is never
// seeded from a test, per the outbox doctrine.)
func TestHTTP_BacklogProbes_ReadTheRealTables(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	age, rows, err := obs.ProbeBacklog(t.Context(), f.Pool)
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if age < 0 || rows < 0 {
		t.Fatalf("negative figures: %v %d", age, rows)
	}
}

// Owner ruling 2026-11-21: the default policy is 8 characters with four classes. A
// tenant that never set a policy accepts an 8-character four-class password on create
// and change, and refuses 7 with min_length alone.
func TestHTTP_PasswordPolicy_DefaultIsEightCharactersWithFourClasses(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	fk := faketest.New(t)
	owner := f.RegisterAndLogin(t, "pweight")
	// "Ab1!cdef" is the alphabet run behind a decoration inside: the common-password block refuses it (review PSR-M2)
	const eight, seven = "Tq7!mzRw", "Tq7!mzR"

	req := ports.CreateUserRequest{Email: fk.Email("seven"), Password: seven, FirstName: "S", LastName: "V"}
	f.RequirePolicyViolation(t, f.AuthedJSON(t, http.MethodPost, "/api/v1/users", owner.AccessToken, req), "password", []string{"min_length"})
	req.Password = eight
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users", owner.AccessToken, req); r.Status != http.StatusCreated {
		t.Fatalf("create with 8 characters and four classes: %d %s", r.Status, r.Body)
	}

	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/auth/change-password", owner.AccessToken,
		ports.ChangePasswordRequest{CurrentPassword: owner.Password, NewPassword: seven})
	f.RequirePolicyViolation(t, r, "new_password", []string{"min_length"})
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/auth/change-password", owner.AccessToken,
		ports.ChangePasswordRequest{CurrentPassword: owner.Password, NewPassword: eight}); r.Status != http.StatusNoContent {
		t.Fatalf("change to 8 characters and four classes: %d %s", r.Status, r.Body)
	}
}
