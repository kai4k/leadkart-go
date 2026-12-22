//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); no goroutines.

package main

import (
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// wantNoStore fails when an answer carrying a secret, an otpauth URI, recovery codes or tokens may be
// cached (review sec2 minor: Cache-Control no-store).
func wantNoStore(t *testing.T, what string, r httpResp) {
	t.Helper()
	if got := r.header.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("%s: Cache-Control %q, want no-store", what, got)
	}
}

func TestE2E_Mfa_SecretsAndTokensAreNeverCached(t *testing.T) {
	t.Parallel()
	f, _ := mfaFixture(t, config.StaffMfaRequired)
	staff := f.registerStaff(t, false)
	token := f.mfaChallenge(t, staff.email, staff.password, ports.ErrCodeMfaEnrolmentRequired)
	r := f.postJSON(t, "/api/v1/auth/login/mfa/enrolment", ports.MfaTokenRequest{MfaToken: token})
	f.wantStatus(t, "enrolment", r, http.StatusOK)
	wantNoStore(t, "the sign-in enrolment (secret, otpauth URI)", r)
	secret := decodeInto[ports.MfaSecretResponse](t, r.body).Secret
	r = f.postJSON(t, "/api/v1/auth/login/mfa/enrolment/confirmation", ports.MfaCodeRequest{MfaToken: token, Code: totpAt(t, secret, time.Now())})
	f.wantStatus(t, "confirmation", r, http.StatusOK)
	wantNoStore(t, "the sign-in confirmation (recovery codes, tokens)", r)
	confirmed := decodeInto[ports.MfaEnrolmentConfirmationResponse](t, r.body)
	session := confirmed.Session

	r = f.authedJSON(t, http.MethodPost, "/api/v1/auth/step-up", session.AccessToken,
		ports.MfaCodeOnlyRequest{Code: totpAt(t, secret, time.Now().Add(30*time.Second))})
	f.wantStatus(t, "step-up", r, http.StatusOK)
	wantNoStore(t, "the step-up (a token)", r)

	token = f.mfaChallenge(t, staff.email, staff.password, ports.ErrCodeMfaRequired)
	r = f.postJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: token, Code: confirmed.RecoveryCodes[0]})
	f.wantStatus(t, "login mfa", r, http.StatusOK)
	if got := r.header.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("the second-factor sign-in (tokens): Cache-Control %q, want no-store", got)
	}
}

// Review sec2 minors: a reset of someone's factor needs the operator's step-up in the last five
// minutes, and a staff target's factor is a super user's only.
func TestE2E_MfaReset_NeedsAFreshStepUpAndASuperUserForStaff(t *testing.T) {
	t.Parallel()
	f, _ := mfaFixture(t, config.StaffMfaRequired)
	staff, _, _ := f.enrolledStaff(t)
	p := permission.IdentityPermissions
	perms := []string{p.Platform.UsersManage, p.Platform.UsersView}
	path := "/api/v1/platform/persons/" + staff.personID + "/mfa-resets"
	reason := ports.MfaResetRequest{Reason: "lost phone, ticket 4412"}

	stale := mintOperatorJWTSteppedUp(t, f, "", perms, true, time.Now().Add(-6*time.Minute))
	if r := f.authedJSON(t, http.MethodPost, path, stale, reason); r.status != http.StatusForbidden || errCodeOf(r) != ports.ErrCodeStepUpRequired {
		t.Fatalf("a reset six minutes after the step-up: %d %s, want 403 step_up_required", r.status, r.body)
	}
	notSuper := mintOperatorJWTSteppedUp(t, f, "", perms, false, time.Now())
	if r := f.authedJSON(t, http.MethodPost, path, notSuper, reason); r.status != http.StatusForbidden {
		t.Fatalf("a non-super reset of a staff factor: %d %s, want 403", r.status, r.body)
	}
	if live, _ := identitytest.CountMfaFactors(t, f.Pool, staff.personID); live != 1 {
		t.Fatalf("the refused resets left %d live factors, want the one held", live)
	}
}
