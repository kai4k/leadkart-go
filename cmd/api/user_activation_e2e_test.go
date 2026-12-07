//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); no goroutines.
//
// arch-test:no-synctest — HTTP round trips and Postgres on the injected clock; no
// time-dependent logic of the test's own.

package main

import (
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// ADR 0079: switched-off members come back in bulk (POST /users/activations). A person Active in no
// other company gets a fresh temporary password, shown once (pre-flight F7); each activated member
// is named in the answer (pre-flight F3).

func (f e2eFixture) activate(t *testing.T, token string, req ports.ActivateUsersRequest) httpResp {
	t.Helper()
	return f.authedJSON(t, http.MethodPost, "/api/v1/users/activations", token, req)
}

// activatedOne activates membershipID alone and answers its entry.
func (f e2eFixture) activatedOne(t *testing.T, token, membershipID string) ports.ActivatedUserDto {
	t.Helper()
	r := f.activate(t, token, ports.ActivateUsersRequest{MembershipIDs: []string{membershipID}})
	f.wantStatus(t, "activate", r, http.StatusOK)
	if cc := r.header.Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control %q, want no-store", cc)
	}
	got := decodeInto[ports.ActivateUsersResponse](t, r.body)
	if len(got.Activated) != 1 || len(got.Skipped) != 0 || got.Activated[0].MembershipID != membershipID {
		t.Fatalf("activation answer %s, want %s activated alone", r.body, membershipID)
	}
	return got.Activated[0]
}

func TestE2E_Activations_TemporaryPasswordSignsInWithForcedChange(t *testing.T) {
	f := newE2EFixture(t)
	owner := f.registerAndLogin(t, "activations")
	m := f.createMember(t, owner, "comeback")
	f.wantStatus(t, "switch off", f.switchOff(t, owner.AccessToken, m.membershipID), http.StatusOK)
	f.wantSignInRefused(t, "the switch-off ended the initial password", m.email, m.password)

	got := f.activatedOne(t, owner.AccessToken, m.membershipID)
	if len(got.TemporaryPassword) < 16 || got.PersonExisted {
		t.Fatalf("temporary password of %d characters, person_existed %v, want one and false", len(got.TemporaryPassword), got.PersonExisted)
	}
	if u := f.getUser(t, owner.AccessToken, m.membershipID); u.Status != "active" {
		t.Fatalf("status after the activation %q, want active", u.Status)
	}
	f.wantMustChange(t, "the activation's temporary password", m.email, got.TemporaryPassword)

	// an Active member named again is skipped, nothing issued
	r := f.activate(t, owner.AccessToken, ports.ActivateUsersRequest{MembershipIDs: []string{m.membershipID}})
	f.wantStatus(t, "activate an active member", r, http.StatusOK)
	if again := decodeInto[ports.ActivateUsersResponse](t, r.body); len(again.Activated) != 0 ||
		len(again.Skipped) != 1 || again.Skipped[0].Code != "not_inactive" {
		t.Fatalf("activating an active member: %s, want skipped not_inactive", r.body)
	}
}

// Pre-flight F7: a member who chose their own password, switched off and activated, gets a fresh
// temporary password like everyone Active nowhere: their own one no longer signs in.
func TestE2E_Activations_ActiveNowhereGetsANewPassword(t *testing.T) {
	f := newE2EFixture(t)
	owner := f.registerAndLogin(t, "activationsown")
	m := f.createMember(t, owner, "ownpass")
	own := "Chosen-By-Me-2026!" + ids.NewV7().String()[24:]
	f.wantStatus(t, "the member changes the initial password", f.authedJSON(t, http.MethodPost, "/api/v1/auth/change-password",
		f.rawLogin(t, m.email, m.password).AccessToken, ports.ChangePasswordRequest{CurrentPassword: m.password, NewPassword: own}), http.StatusNoContent)
	f.wantStatus(t, "switch off", f.switchOff(t, owner.AccessToken, m.membershipID), http.StatusOK)

	got := f.activatedOne(t, owner.AccessToken, m.membershipID)
	if got.TemporaryPassword == "" || got.PersonExisted {
		t.Fatalf("temporary password %q, person_existed %v, want one and false", got.TemporaryPassword, got.PersonExisted)
	}
	if got.Email != m.email || got.Name != "ownpass Member" {
		t.Fatalf("named %q <%s>, want %q <%s>", got.Name, got.Email, "ownpass Member", m.email)
	}
	f.wantSignInRefused(t, "the member's own password", m.email, own)
	f.wantMustChange(t, "the activation's temporary password", m.email, got.TemporaryPassword)
}

func TestE2E_Activations_BodyRules(t *testing.T) {
	f := newE2EFixture(t)
	owner := f.registerAndLogin(t, "activationsbody")
	m := f.createMember(t, owner, "paused")
	f.wantStatus(t, "switch off", f.switchOff(t, owner.AccessToken, m.membershipID), http.StatusOK)

	tooMany := make([]string, 51)
	for i := range tooMany {
		tooMany[i] = ids.NewV7().String()
	}
	for name, req := range map[string]ports.ActivateUsersRequest{
		"both":       {MembershipIDs: []string{m.membershipID}, AllInactive: true},
		"neither":    {},
		"51 ids":     {MembershipIDs: tooMany},
		"a repeated": {MembershipIDs: []string{m.membershipID, m.membershipID}},
		"not a uuid": {MembershipIDs: []string{"nope"}},
	} {
		f.wantForbidden(t, name, f.activate(t, owner.AccessToken, req), http.StatusBadRequest, ports.ErrCodeInvalidBody)
	}

	// a manager-tier member may not activate anyone
	hr := f.createMember(t, owner, "hr")
	f.assignRole(t, owner.AccessToken, hr.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.HrManager))
	hrTok := f.loginToken(t, hr.email, hr.password)
	if r := f.activate(t, hrTok, ports.ActivateUsersRequest{MembershipIDs: []string{m.membershipID}}); r.status != http.StatusForbidden {
		t.Fatalf("a manager-tier caller: %d %s, want 403", r.status, r.body)
	}

	// all_inactive pages the company's switched-off members and names each one
	r := f.activate(t, owner.AccessToken, ports.ActivateUsersRequest{AllInactive: true})
	f.wantStatus(t, "activate all", r, http.StatusOK)
	all := decodeInto[ports.ActivateUsersResponse](t, r.body)
	if len(all.Activated) != 1 || all.Activated[0].MembershipID != m.membershipID || all.Activated[0].Email != m.email || all.Remaining != 0 || all.NotAllowed != 0 {
		t.Fatalf("activate all: %s, want %s alone, nothing remaining", r.body, m.membershipID)
	}
}

// One call is one attempt from the acting person's budget (rate_limit.user_activation): the call
// over the burst is 429 with Retry-After.
func TestE2E_Activations_BudgetSpent(t *testing.T) {
	f := newE2EFixture(t)
	owner := f.registerAndLogin(t, "activationsbudget")
	burst := config.Defaults().RateLimit.UserActivation.Burst
	for i := range burst {
		if r := f.activate(t, owner.AccessToken, ports.ActivateUsersRequest{AllInactive: true}); r.status != http.StatusOK {
			t.Fatalf("call %d of the burst of %d: %d %s", i+1, burst, r.status, r.body)
		}
	}
	over := f.activate(t, owner.AccessToken, ports.ActivateUsersRequest{AllInactive: true})
	f.wantForbidden(t, "the call over the budget", over, http.StatusTooManyRequests, ports.ErrCodeRateLimited)
	if over.header.Get("Retry-After") == "" {
		t.Fatal("a 429 without Retry-After")
	}
}
