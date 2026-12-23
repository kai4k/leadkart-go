//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); no goroutines.
//
// arch-test:no-synctest — HTTP round trips and Postgres on the injected clock; no
// time-dependent logic of the test's own.

package ports_test

import (
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// ADR 0079: switched-off members come back in bulk (POST /users/activations). A person Active in no
// other company gets a fresh temporary password, shown once (pre-flight F7); each activated member
// is named in the answer (pre-flight F3).

func TestHTTP_Activations_TemporaryPasswordSignsInWithForcedChange(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "activations")
	m := f.CreateMember(t, owner, "comeback")
	f.WantStatus(t, "switch off", f.SwitchOff(t, owner.AccessToken, m.MembershipID), http.StatusOK)
	f.WantSwitchedOff(t, "the switch-off ended the initial password", m.Email, m.Password)

	got := f.ActivatedOne(t, owner.AccessToken, m.MembershipID)
	if len(got.TemporaryPassword) < 16 {
		t.Fatalf("temporary password of %d characters, want one", len(got.TemporaryPassword))
	}
	if u := f.GetUser(t, owner.AccessToken, m.MembershipID); u.Status != "active" {
		t.Fatalf("status after the activation %q, want active", u.Status)
	}
	f.WantMustChange(t, "the activation's temporary password", m.Email, got.TemporaryPassword)

	// an Active member named again is skipped, nothing issued
	r := f.Activate(t, owner.AccessToken, ports.ActivateUsersRequest{MembershipIDs: []string{m.MembershipID}})
	f.WantStatus(t, "activate an active member", r, http.StatusOK)
	if again := hosttest.DecodeInto[ports.ActivateUsersResponse](t, r.Body); len(again.Activated) != 0 ||
		len(again.Skipped) != 1 || again.Skipped[0].Code != "not_inactive" {
		t.Fatalf("activating an active member: %s, want skipped not_inactive", r.Body)
	}
}

// A member who chose their own password, switched off and activated, gets a fresh temporary
// password like everyone (ADR 0079 amendment): their own one no longer signs in.
func TestHTTP_Activations_ActiveNowhereGetsANewPassword(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "activationsown")
	m := f.CreateMember(t, owner, "ownpass")
	own := "Chosen-By-Me-2026!" + ids.NewV7().String()[24:]
	f.WantStatus(t, "the member changes the initial password", f.AuthedJSON(t, http.MethodPost, "/api/v1/auth/change-password",
		f.RawLogin(t, m.Email, m.Password).AccessToken, ports.ChangePasswordRequest{CurrentPassword: m.Password, NewPassword: own}), http.StatusNoContent)
	f.WantStatus(t, "switch off", f.SwitchOff(t, owner.AccessToken, m.MembershipID), http.StatusOK)

	got := f.ActivatedOne(t, owner.AccessToken, m.MembershipID)
	if got.TemporaryPassword == "" {
		t.Fatal("no temporary password")
	}
	if got.Email != m.Email || got.Name != m.DisplayName() {
		t.Fatalf("named %q <%s>, want %q <%s>", got.Name, got.Email, m.DisplayName(), m.Email)
	}
	f.WantSignInRefused(t, "the member's own password", m.Email, own)
	f.WantMustChange(t, "the activation's temporary password", m.Email, got.TemporaryPassword)
}

func TestHTTP_Activations_BodyRules(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "activationsbody")
	m := f.CreateMember(t, owner, "paused")
	f.WantStatus(t, "switch off", f.SwitchOff(t, owner.AccessToken, m.MembershipID), http.StatusOK)

	tooMany := make([]string, 51)
	for i := range tooMany {
		tooMany[i] = ids.NewV7().String()
	}
	for name, req := range map[string]ports.ActivateUsersRequest{
		"both":       {MembershipIDs: []string{m.MembershipID}, AllInactive: true},
		"neither":    {},
		"51 ids":     {MembershipIDs: tooMany},
		"a repeated": {MembershipIDs: []string{m.MembershipID, m.MembershipID}},
		"not a uuid": {MembershipIDs: []string{"nope"}},
	} {
		f.WantForbidden(t, name, f.Activate(t, owner.AccessToken, req), http.StatusBadRequest, ports.ErrCodeInvalidBody)
	}

	// a manager-tier member may not activate anyone
	hr := f.CreateMember(t, owner, "hr")
	f.AssignRole(t, owner.AccessToken, hr.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.HrManager))
	hrTok := f.LoginToken(t, hr.Email, hr.Password)
	if r := f.Activate(t, hrTok, ports.ActivateUsersRequest{MembershipIDs: []string{m.MembershipID}}); r.Status != http.StatusForbidden {
		t.Fatalf("a manager-tier caller: %d %s, want 403", r.Status, r.Body)
	}

	// all_inactive pages the company's switched-off members and names each one
	r := f.Activate(t, owner.AccessToken, ports.ActivateUsersRequest{AllInactive: true})
	f.WantStatus(t, "activate all", r, http.StatusOK)
	all := hosttest.DecodeInto[ports.ActivateUsersResponse](t, r.Body)
	if len(all.Activated) != 1 || all.Activated[0].MembershipID != m.MembershipID || all.Activated[0].Email != m.Email || all.Remaining != 0 || all.NotAllowed != 0 {
		t.Fatalf("activate all: %s, want %s alone, nothing remaining", r.Body, m.MembershipID)
	}
}

// One call is one attempt from the acting person's budget (rate_limit.user_activation): the call
// over the burst is 429 with Retry-After.
func TestHTTP_Activations_BudgetSpent(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "activationsbudget")
	burst := config.Defaults().RateLimit.UserActivation.Burst
	for i := range burst {
		if r := f.Activate(t, owner.AccessToken, ports.ActivateUsersRequest{AllInactive: true}); r.Status != http.StatusOK {
			t.Fatalf("call %d of the burst of %d: %d %s", i+1, burst, r.Status, r.Body)
		}
	}
	over := f.Activate(t, owner.AccessToken, ports.ActivateUsersRequest{AllInactive: true})
	f.WantForbidden(t, "the call over the budget", over, http.StatusTooManyRequests, ports.ErrCodeRateLimited)
	if over.Header.Get("Retry-After") == "" {
		t.Fatal("a 429 without Retry-After")
	}
}
