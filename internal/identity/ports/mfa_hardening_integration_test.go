//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); no goroutines.

package ports_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// wantNoStore fails when an answer carrying a secret, an otpauth URI, recovery codes or tokens may be
// cached (review sec2 minor: Cache-Control no-store).
func wantNoStore(t *testing.T, what string, r hosttest.HttpResp) {
	t.Helper()
	if got := r.Header.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("%s: Cache-Control %q, want no-store", what, got)
	}
}

func TestHTTP_Mfa_SecretsAndTokensAreNeverCached(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.MfaFixture(t, config.StaffMfaRequired)
	staff := f.RegisterStaff(t, false)
	token := f.MfaChallenge(t, staff.Email, staff.Password, ports.ErrCodeMfaEnrolmentRequired)
	r := f.PostJSON(t, "/api/v1/auth/login/mfa/enrolment", ports.MfaTokenRequest{MfaToken: token})
	f.WantStatus(t, "enrolment", r, http.StatusOK)
	wantNoStore(t, "the sign-in enrolment (secret, otpauth URI)", r)
	secret := hosttest.DecodeInto[ports.MfaSecretResponse](t, r.Body).Secret
	r = f.PostJSON(t, "/api/v1/auth/login/mfa/enrolment/confirmation", ports.MfaCodeRequest{MfaToken: token, Code: hosttest.TotpAt(t, secret, time.Now())})
	f.WantStatus(t, "confirmation", r, http.StatusOK)
	wantNoStore(t, "the sign-in confirmation (recovery codes, tokens)", r)
	confirmed := hosttest.DecodeInto[ports.MfaEnrolmentConfirmationResponse](t, r.Body)
	session := confirmed.Session

	r = f.AuthedJSON(t, http.MethodPost, "/api/v1/auth/step-up", session.AccessToken,
		ports.MfaCodeOnlyRequest{Code: hosttest.TotpAt(t, secret, time.Now().Add(30*time.Second))})
	f.WantStatus(t, "step-up", r, http.StatusOK)
	wantNoStore(t, "the step-up (a token)", r)

	token = f.MfaChallenge(t, staff.Email, staff.Password, ports.ErrCodeMfaRequired)
	r = f.PostJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: token, Code: confirmed.RecoveryCodes[0]})
	f.WantStatus(t, "login mfa", r, http.StatusOK)
	if got := r.Header.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("the second-factor sign-in (tokens): Cache-Control %q, want no-store", got)
	}
}

// Review sec2 minors: a reset of someone's factor needs the operator's step-up in the last five
// minutes, and a staff target's factor is a super user's only.
func TestHTTP_MfaReset_NeedsAFreshStepUpAndASuperUserForStaff(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.MfaFixture(t, config.StaffMfaRequired)
	staff, _, _ := f.EnrolledStaff(t)
	p := permission.IdentityPermissions
	perms := []string{p.Platform.UsersManage, p.Platform.UsersView}
	path := "/api/v1/platform/persons/" + staff.PersonID + "/mfa-resets"
	reason := ports.MfaResetRequest{Reason: "lost phone, ticket 4412"}

	stale := hosttest.MintOperatorJWTSteppedUp(t, f, "", perms, true, time.Now().Add(-6*time.Minute))
	if r := f.AuthedJSON(t, http.MethodPost, path, stale, reason); r.Status != http.StatusForbidden || hosttest.ErrCodeOf(r) != ports.ErrCodeStepUpRequired {
		t.Fatalf("a reset six minutes after the step-up: %d %s, want 403 step_up_required", r.Status, r.Body)
	}
	notSuper := hosttest.MintOperatorJWTSteppedUp(t, f, "", perms, false, time.Now())
	if r := f.AuthedJSON(t, http.MethodPost, path, notSuper, reason); r.Status != http.StatusForbidden {
		t.Fatalf("a non-super reset of a staff factor: %d %s, want 403", r.Status, r.Body)
	}
	if live, _ := identitytest.CountMfaFactors(t, f.Pool, staff.PersonID); live != 1 {
		t.Fatalf("the refused resets left %d live factors, want the one held", live)
	}
}
