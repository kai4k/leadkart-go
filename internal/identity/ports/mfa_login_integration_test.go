//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); no goroutines.

package ports_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// Staff two-step sign-in (production lane Task 14, spec "Two-step sign-in: order and modes"). The
// harness runs optional (a person with a factor is asked; nobody is forced to enrol); every
// enrolment test runs required, as production does.

func TestHTTP_Login_StaffWithoutFactorMustEnrol(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.MfaFixture(t, config.StaffMfaRequired)
	staff := f.RegisterStaff(t, false)
	if f.MfaChallenge(t, staff.Email, staff.Password, ports.ErrCodeMfaEnrolmentRequired) == "" {
		t.Fatal("no challenge token")
	}
}

func TestHTTP_Login_EnrolConfirmAnswersSessionAndTenCodes(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.MfaFixture(t, config.StaffMfaRequired)
	staff := f.RegisterStaff(t, false)
	token := f.MfaChallenge(t, staff.Email, staff.Password, ports.ErrCodeMfaEnrolmentRequired)
	s := f.Enrol(t, token)
	out := f.ConfirmEnrolment(t, token, s.Secret)
	if len(out.RecoveryCodes) != mfa.RecoveryCodeCount || out.Session == nil || out.CompanyChoice != nil {
		t.Fatalf("confirmation %+v, want ten codes and a session only", out)
	}
	hosttest.WantSecondFactorSession(t, *out.Session)
	// The next sign-in asks the code, no enrolment.
	f.MfaChallenge(t, staff.Email, staff.Password, ports.ErrCodeMfaRequired)
}

func TestHTTP_Login_StaffWithFactorNeedsCode(t *testing.T) {
	t.Parallel()
	f, w := hosttest.MfaFixture(t, config.StaffMfaOptional)
	staff := f.RegisterStaff(t, false)
	secret := hosttest.SeedFactor(t, w, staff.PersonID)
	token := f.MfaChallenge(t, staff.Email, staff.Password, ports.ErrCodeMfaRequired)
	r := f.PostJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: token, Code: hosttest.TotpAt(t, secret, time.Now())})
	if r.Status != http.StatusOK {
		t.Fatalf("login mfa: %d %s, want 200", r.Status, r.Body)
	}
	hosttest.WantSecondFactorSession(t, hosttest.DecodeInto[ports.LoginResponse](t, r.Body))
}

func TestHTTP_Login_WrongCodeCountsTowardLockout(t *testing.T) {
	t.Parallel()
	f, w := hosttest.MfaFixture(t, config.StaffMfaOptional)
	staff := f.RegisterStaff(t, false)
	hosttest.SeedFactor(t, w, staff.PersonID)
	// The password attempt stays counted while the factor is asked (one of ten), so the first wrong
	// code leaves eight.
	token := f.MfaChallenge(t, staff.Email, staff.Password, ports.ErrCodeMfaRequired)
	r := f.PostJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: token, Code: "000000"})
	if r.Status != http.StatusUnauthorized || hosttest.ErrCodeOf(r) != ports.ErrCodeMfaCodeInvalid {
		t.Fatalf("wrong code: %d %s, want 401 mfa_code_invalid", r.Status, r.Body)
	}
	if left := hosttest.DecodeInto[ports.MfaCodeInvalidProblem](t, r.Body).AttemptsLeft; left != 8 {
		t.Fatalf("attempts_left %d, want 8", left)
	}
	// Wrong codes and the passwords that fetch new challenges lock the sign-in at the tenth.
	for range 4 {
		f.PostJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: token, Code: "000000"})
	}
	token = f.MfaChallenge(t, staff.Email, staff.Password, ports.ErrCodeMfaRequired)
	var last hosttest.HttpResp
	for range 3 {
		last = f.PostJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: token, Code: "000000"})
	}
	if last.Status != http.StatusLocked {
		t.Fatalf("the tenth attempt: %d %s, want 423", last.Status, last.Body)
	}
	if r := f.LoginRaw(t, staff.Email, staff.Password); r.Status != http.StatusLocked {
		t.Fatalf("the password after the lock: %d %s, want 423", r.Status, r.Body)
	}
}

func TestHTTP_Login_ChallengeExpiresAfterFiveWrongCodes(t *testing.T) {
	t.Parallel()
	f, w := hosttest.MfaFixture(t, config.StaffMfaOptional)
	staff := f.RegisterStaff(t, false)
	secret := hosttest.SeedFactor(t, w, staff.PersonID)
	token := f.MfaChallenge(t, staff.Email, staff.Password, ports.ErrCodeMfaRequired)
	for i := range command.MfaChallengeAttempts {
		r := f.PostJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: token, Code: "000000"})
		if hosttest.ErrCodeOf(r) != ports.ErrCodeMfaCodeInvalid {
			t.Fatalf("wrong code %d: %d %s", i+1, r.Status, r.Body)
		}
	}
	r := f.PostJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: token, Code: hosttest.TotpAt(t, secret, time.Now())})
	if r.Status != http.StatusUnauthorized || hosttest.ErrCodeOf(r) != ports.ErrCodeMfaChallengeExpired {
		t.Fatalf("a right code after five wrong ones: %d %s, want 401 mfa_challenge_expired", r.Status, r.Body)
	}
}

func TestHTTP_Login_RecoveryCodeSignsInOnce(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.MfaFixture(t, config.StaffMfaRequired)
	staff := f.RegisterStaff(t, false)
	token := f.MfaChallenge(t, staff.Email, staff.Password, ports.ErrCodeMfaEnrolmentRequired)
	codes := f.ConfirmEnrolment(t, token, f.Enrol(t, token).Secret).RecoveryCodes

	token = f.MfaChallenge(t, staff.Email, staff.Password, ports.ErrCodeMfaRequired)
	r := f.PostJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: token, Code: codes[0]})
	f.WantStatus(t, "a recovery code", r, http.StatusOK)
	hosttest.WantSecondFactorSession(t, hosttest.DecodeInto[ports.LoginResponse](t, r.Body))

	token = f.MfaChallenge(t, staff.Email, staff.Password, ports.ErrCodeMfaRequired)
	r = f.PostJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: token, Code: codes[0]})
	if r.Status != http.StatusUnauthorized || hosttest.ErrCodeOf(r) != ports.ErrCodeMfaCodeInvalid {
		t.Fatalf("the same recovery code again: %d %s, want 401 mfa_code_invalid", r.Status, r.Body)
	}
	if used := identitytest.CountUsedRecoveryCodes(t, f.Pool, staff.PersonID); used != 1 {
		t.Fatalf("%d recovery codes used, want 1", used)
	}
}

func TestHTTP_Login_CompanyMemberIsNotAsked(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.MfaFixture(t, config.StaffMfaRequired)
	co := f.RegisterOnly(t, "plain")
	identitytest.ClearMustChangePassword(t, f.Pool, co.Email)
	r := f.LoginRaw(t, co.Email, co.Password)
	f.WantStatus(t, "a company member's sign-in", r, http.StatusOK)
	amr, _ := hosttest.TokenClaims(t, hosttest.DecodeInto[ports.LoginResponse](t, r.Body).AccessToken)["amr"].([]any)
	if len(amr) != 1 || amr[0] != "pwd" {
		t.Fatalf("amr %v, want [pwd]", amr)
	}
}

func TestHTTP_Login_MfaThenCompanyChoice(t *testing.T) {
	t.Parallel()
	f, w := hosttest.MfaFixture(t, config.StaffMfaOptional)
	two := f.ActiveInTwo(t)
	secret := hosttest.SeedFactor(t, w, two.Person.PersonID)
	token := f.MfaChallenge(t, two.Person.Email, two.Person.Password, ports.ErrCodeMfaRequired)
	r := f.PostJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: token, Code: hosttest.TotpAt(t, secret, time.Now())})
	if r.Status != http.StatusForbidden || hosttest.ErrCodeOf(r) != ports.ErrCodeCompanyChoiceRequired {
		t.Fatalf("the code of a person in two companies: %d %s, want 403 company_choice_required", r.Status, r.Body)
	}
	choice := hosttest.DecodeInto[ports.CompanyChoiceRequiredProblem](t, r.Body)
	if len(choice.Companies) != 2 || choice.Companies[0].TenantID != two.B.TenantID || choice.Companies[1].TenantID != two.A.TenantID {
		t.Fatalf("companies %+v, want alpha then zeta", choice.Companies)
	}
	r = f.PostJSON(t, "/api/v1/auth/login/company", ports.CompanyChoiceRequest{CompanyChoiceToken: choice.CompanyChoiceToken, MembershipID: two.Person.MembershipID})
	f.WantStatus(t, "choose zeta", r, http.StatusOK)
	hosttest.WantSecondFactorSession(t, hosttest.DecodeInto[ports.LoginResponse](t, r.Body))
}

// Review sec2 M-8 (round 2 item 6): a challenge is used once on the multi-company path too. Its right
// code opens no session there (it answers the company choice), yet a second good code on the same
// challenge (the authenticator's next step) is refused as a spent challenge and mints no second choice.
func TestHTTP_Login_AMultiCompanyChallengeIsUsedOnce(t *testing.T) {
	t.Parallel()
	f, w := hosttest.MfaFixture(t, config.StaffMfaOptional)
	two := f.ActiveInTwo(t)
	secret := hosttest.SeedFactor(t, w, two.Person.PersonID)
	token := f.MfaChallenge(t, two.Person.Email, two.Person.Password, ports.ErrCodeMfaRequired)
	r := f.PostJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: token, Code: hosttest.TotpAt(t, secret, time.Now())})
	if r.Status != http.StatusForbidden || hosttest.ErrCodeOf(r) != ports.ErrCodeCompanyChoiceRequired {
		t.Fatalf("the first code: %d %s, want 403 company_choice_required", r.Status, r.Body)
	}

	r = f.PostJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: token, Code: hosttest.TotpAt(t, secret, time.Now().Add(30*time.Second))})
	if r.Status != http.StatusUnauthorized || hosttest.ErrCodeOf(r) != ports.ErrCodeMfaChallengeExpired {
		t.Fatalf("a second good code on the spent challenge: %d %s, want 401 mfa_challenge_expired", r.Status, r.Body)
	}
	if strings.Contains(string(r.Body), "company_choice_token") {
		t.Fatalf("the spent challenge minted another company choice: %s", r.Body)
	}
}

func TestHTTP_Login_OptionalModeAsksOnlyEnrolled(t *testing.T) {
	t.Parallel()
	f, w := hosttest.MfaFixture(t, config.StaffMfaOptional)
	staff := f.RegisterStaff(t, false)
	if r := f.LoginRaw(t, staff.Email, staff.Password); r.Status != http.StatusOK {
		t.Fatalf("an unenrolled staff member in optional: %d %s, want 200 (not asked)", r.Status, r.Body)
	}
	hosttest.SeedFactor(t, w, staff.PersonID)
	f.MfaChallenge(t, staff.Email, staff.Password, ports.ErrCodeMfaRequired)
}

func TestHTTP_Login_EnrolThenCompanyChoiceKeepsCodes(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.MfaFixture(t, config.StaffMfaRequired)
	owner := f.RegisterStaff(t, false)
	m, alphaID := f.MemberJoinsStaff(t, f.EnrolledStaffToken(t, owner))
	token := f.MfaChallenge(t, m.Email, m.Password, ports.ErrCodeMfaEnrolmentRequired)
	out := f.ConfirmEnrolment(t, token, f.Enrol(t, token).Secret)
	if len(out.RecoveryCodes) != mfa.RecoveryCodeCount || out.Session != nil || out.CompanyChoice == nil ||
		out.CompanyChoice.CompanyChoiceToken == "" || len(out.CompanyChoice.Companies) != 2 {
		t.Fatalf("confirmation %+v, want ten codes and a company choice of two", out)
	}
	if out.CompanyChoice.Companies[0].TenantID != alphaID || out.CompanyChoice.Companies[1].TenantID != owner.TenantID {
		t.Fatalf("companies %+v, want alpha then Platform", out.CompanyChoice.Companies)
	}
	r := f.PostJSON(t, "/api/v1/auth/login/company", ports.CompanyChoiceRequest{CompanyChoiceToken: out.CompanyChoice.CompanyChoiceToken, MembershipID: m.MembershipID})
	f.WantStatus(t, "choose alpha after enrolment", r, http.StatusOK)
	hosttest.WantSecondFactorSession(t, hosttest.DecodeInto[ports.LoginResponse](t, r.Body))
}

func TestHTTP_Login_EnrolThenMustChangeKeepsCodes(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.MfaFixture(t, config.StaffMfaRequired)
	staff := f.RegisterStaff(t, true)
	token := f.MfaChallenge(t, staff.Email, staff.Password, ports.ErrCodeMfaEnrolmentRequired)
	out := f.ConfirmEnrolment(t, token, f.Enrol(t, token).Secret)
	if len(out.RecoveryCodes) != mfa.RecoveryCodeCount || out.Session == nil || !out.Session.MustChangePassword {
		t.Fatalf("confirmation %+v, want ten codes and a session that must change its password", out)
	}
}

func TestHTTP_Login_EnrolmentSameChallengeSameFactor(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.MfaFixture(t, config.StaffMfaRequired)
	staff := f.RegisterStaff(t, false)
	token := f.MfaChallenge(t, staff.Email, staff.Password, ports.ErrCodeMfaEnrolmentRequired)
	first, second := f.Enrol(t, token), f.Enrol(t, token)
	if first != second {
		t.Fatalf("two enrolment calls of one challenge: %+v then %+v, want the same factor", first, second)
	}
	f.ConfirmEnrolment(t, token, first.Secret)
}

func TestHTTP_Login_EnrolmentNewChallengeRevokesTheOld(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.MfaFixture(t, config.StaffMfaRequired)
	staff := f.RegisterStaff(t, false)
	old := f.MfaChallenge(t, staff.Email, staff.Password, ports.ErrCodeMfaEnrolmentRequired)
	oldSecret := f.Enrol(t, old).Secret
	token := f.MfaChallenge(t, staff.Email, staff.Password, ports.ErrCodeMfaEnrolmentRequired)
	s := f.Enrol(t, token)
	if s.Secret == oldSecret {
		t.Fatal("a new challenge answered the earlier challenge's secret")
	}
	if live, revoked := identitytest.CountMfaFactors(t, f.Pool, staff.PersonID); revoked != 1 || live != 1 {
		t.Fatalf("%d revoked and %d live factors, want 1 and 1", revoked, live)
	}
	// The earlier challenge's factor is gone: its confirmation is refused.
	r := f.PostJSON(t, "/api/v1/auth/login/mfa/enrolment/confirmation", ports.MfaCodeRequest{MfaToken: old, Code: hosttest.TotpAt(t, oldSecret, time.Now())})
	if r.Status != http.StatusUnauthorized || hosttest.ErrCodeOf(r) != ports.ErrCodeMfaChallengeExpired {
		t.Fatalf("the earlier challenge's confirmation: %d %s, want 401 mfa_challenge_expired", r.Status, r.Body)
	}
	out := f.ConfirmEnrolment(t, token, s.Secret)
	if !slices.ContainsFunc(out.RecoveryCodes, func(c string) bool { return len(c) == 11 }) {
		t.Fatalf("codes %v, want xxxxx-xxxxx", out.RecoveryCodes)
	}
}
