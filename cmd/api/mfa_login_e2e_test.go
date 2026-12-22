//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); no goroutines.

package main

import (
	"encoding/base32"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// Staff two-step sign-in (production lane Task 14, spec "Two-step sign-in: order and modes"). The
// harness runs optional (a person with a factor is asked; nobody is forced to enrol); every
// enrolment test runs required, as production does.

// mfaFixture is the chain fixture in the given staff MFA mode, with a generous MFA budget (the
// lockout tests send more codes than one person's per-minute budget allows).
func mfaFixture(t *testing.T, mode string) (e2eFixture, identityWiring) {
	t.Helper()
	return newE2EChainFixture(t, func(c *config.AppConfig) {
		c.Identity.StaffMfa = mode
		c.RateLimit.Mfa = config.RouteLimit{PerMinute: 6000, Burst: 1000}
	})
}

// staffMember is a person Active in the platform company (registered through the command, as
// cmd/bootstrap does), with a password they sign in with.
type staffMember struct {
	tenantID, personID, membershipID, email, password string
}

// registerStaff onboards the platform company and its owner; mustChange keeps the owner's
// temporary-credential flag (cleared otherwise).
func (f e2eFixture) registerStaff(t *testing.T, mustChange bool) staffMember {
	t.Helper()
	sl, err := slug.New(tenant.PlatformSlug)
	if err != nil {
		t.Fatalf("slug: %v", err)
	}
	suffix := ids.NewV7().String()[28:]
	addr, err := email.New("staff-" + suffix + "@e2e.test")
	if err != nil {
		t.Fatalf("email: %v", err)
	}
	password := "Correct-Horse-Battery-9!" + suffix
	out, err := f.app.Commands.RegisterTenant.Handle(t.Context(), command.RegisterTenantCommand{
		Slug: sl, LegalName: "Platform Pvt Ltd", DisplayName: "Platform",
		AdminEmail: addr, AdminPassword: password, AdminFirstName: "Staff", AdminLastName: "Member",
	})
	if err != nil {
		t.Fatalf("register the platform company: %v", err)
	}
	if !mustChange {
		identitytest.ClearMustChangePassword(t, f.Pool, addr.String())
	}
	return staffMember{tenantID: string(out.TenantID), personID: string(out.PersonID), membershipID: string(out.MembershipID), email: addr.String(), password: password}
}

// login posts the password and answers the raw response.
func (f e2eFixture) loginRaw(t *testing.T, addr, password string) httpResp {
	t.Helper()
	return f.postJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: addr, Password: password, DeviceLabel: "e2e"})
}

// mfaChallenge signs in and wants the 403 code (mfa_required or mfa_enrolment_required) with a token.
func (f e2eFixture) mfaChallenge(t *testing.T, addr, password, code string) string {
	t.Helper()
	r := f.loginRaw(t, addr, password)
	if r.status != http.StatusForbidden || errCodeOf(r) != code {
		t.Fatalf("login: %d %s, want 403 %s", r.status, r.body, code)
	}
	p := decodeInto[ports.MfaChallengeProblem](t, r.body)
	if p.MfaToken == "" || p.ExpiresAt.IsZero() {
		t.Fatalf("challenge %+v without a token or expiry", p)
	}
	return p.MfaToken
}

// enrol starts the enrolment of a challenge and answers the secret.
func (f e2eFixture) enrol(t *testing.T, token string) ports.MfaSecretResponse {
	t.Helper()
	r := f.postJSON(t, "/api/v1/auth/login/mfa/enrolment", ports.MfaTokenRequest{MfaToken: token})
	f.wantStatus(t, "enrolment", r, http.StatusOK)
	s := decodeInto[ports.MfaSecretResponse](t, r.body)
	if s.Secret == "" || s.OTPAuthURI == "" {
		t.Fatalf("enrolment %+v without a secret or URI", s)
	}
	return s
}

// totpAt is the authenticator's code for the base32 secret at at.
func totpAt(t *testing.T, secret string, at time.Time) string {
	t.Helper()
	code, err := totp.GenerateCodeCustom(secret, at, totp.ValidateOpts{Period: 30, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
	if err != nil {
		t.Fatalf("totp: %v", err)
	}
	return code
}

// confirmEnrolment confirms with the current code and wants the 200.
func (f e2eFixture) confirmEnrolment(t *testing.T, token, secret string) ports.MfaEnrolmentConfirmationResponse {
	t.Helper()
	r := f.postJSON(t, "/api/v1/auth/login/mfa/enrolment/confirmation", ports.MfaCodeRequest{MfaToken: token, Code: totpAt(t, secret, time.Now())})
	f.wantStatus(t, "enrolment confirmation", r, http.StatusOK)
	return decodeInto[ports.MfaEnrolmentConfirmationResponse](t, r.body)
}

// seedFactor gives the person a confirmed factor (its step used a minute ago, so the current code
// is good) and answers its base32 secret.
func seedFactor(t *testing.T, w identityWiring, personID string) string {
	t.Helper()
	secret := []byte("0123456789abcdefghij")
	past := time.Now().Add(-time.Minute)
	f, err := mfa.NewFactor(ids.NewV7().String(), personID, "", secret, w.MfaBox, past)
	if err != nil {
		t.Fatalf("new factor: %v", err)
	}
	b32 := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(secret)
	if err := f.Confirm(totpAt(t, b32, past), w.MfaBox, past); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if err := w.MfaFactors.Add(t.Context(), f); err != nil {
		t.Fatalf("add factor: %v", err)
	}
	return b32
}

// wantSecondFactorSession checks a session answer: tokens present and amr ["pwd","otp"].
func wantSecondFactorSession(t *testing.T, s ports.LoginResponse) {
	t.Helper()
	if s.AccessToken == "" || s.RefreshToken == "" {
		t.Fatalf("session %+v without tokens", s)
	}
	amr, _ := tokenClaims(t, s.AccessToken)["amr"].([]any)
	if len(amr) != 2 || amr[0] != "pwd" || amr[1] != "otp" {
		t.Fatalf("amr %v, want [pwd otp]", amr)
	}
}

func TestE2E_Login_StaffWithoutFactorMustEnrol(t *testing.T) {
	t.Parallel()
	f, _ := mfaFixture(t, config.StaffMfaRequired)
	staff := f.registerStaff(t, false)
	if f.mfaChallenge(t, staff.email, staff.password, ports.ErrCodeMfaEnrolmentRequired) == "" {
		t.Fatal("no challenge token")
	}
}

func TestE2E_Login_EnrolConfirmAnswersSessionAndTenCodes(t *testing.T) {
	t.Parallel()
	f, _ := mfaFixture(t, config.StaffMfaRequired)
	staff := f.registerStaff(t, false)
	token := f.mfaChallenge(t, staff.email, staff.password, ports.ErrCodeMfaEnrolmentRequired)
	s := f.enrol(t, token)
	out := f.confirmEnrolment(t, token, s.Secret)
	if len(out.RecoveryCodes) != mfa.RecoveryCodeCount || out.Session == nil || out.CompanyChoice != nil {
		t.Fatalf("confirmation %+v, want ten codes and a session only", out)
	}
	wantSecondFactorSession(t, *out.Session)
	// The next sign-in asks the code, no enrolment.
	f.mfaChallenge(t, staff.email, staff.password, ports.ErrCodeMfaRequired)
}

func TestE2E_Login_StaffWithFactorNeedsCode(t *testing.T) {
	t.Parallel()
	f, w := mfaFixture(t, config.StaffMfaOptional)
	staff := f.registerStaff(t, false)
	secret := seedFactor(t, w, staff.personID)
	token := f.mfaChallenge(t, staff.email, staff.password, ports.ErrCodeMfaRequired)
	r := f.postJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: token, Code: totpAt(t, secret, time.Now())})
	if r.status != http.StatusOK {
		t.Fatalf("login mfa: %d %s, want 200", r.status, r.body)
	}
	wantSecondFactorSession(t, decodeInto[ports.LoginResponse](t, r.body))
}

func TestE2E_Login_WrongCodeCountsTowardLockout(t *testing.T) {
	t.Parallel()
	f, w := mfaFixture(t, config.StaffMfaOptional)
	staff := f.registerStaff(t, false)
	seedFactor(t, w, staff.personID)
	// The password attempt stays counted while the factor is asked (one of ten), so the first wrong
	// code leaves eight.
	token := f.mfaChallenge(t, staff.email, staff.password, ports.ErrCodeMfaRequired)
	r := f.postJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: token, Code: "000000"})
	if r.status != http.StatusUnauthorized || errCodeOf(r) != ports.ErrCodeMfaCodeInvalid {
		t.Fatalf("wrong code: %d %s, want 401 mfa_code_invalid", r.status, r.body)
	}
	if left := decodeInto[ports.MfaCodeInvalidProblem](t, r.body).AttemptsLeft; left != 8 {
		t.Fatalf("attempts_left %d, want 8", left)
	}
	// Wrong codes and the passwords that fetch new challenges lock the sign-in at the tenth.
	for range 4 {
		f.postJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: token, Code: "000000"})
	}
	token = f.mfaChallenge(t, staff.email, staff.password, ports.ErrCodeMfaRequired)
	var last httpResp
	for range 3 {
		last = f.postJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: token, Code: "000000"})
	}
	if last.status != http.StatusLocked {
		t.Fatalf("the tenth attempt: %d %s, want 423", last.status, last.body)
	}
	if r := f.loginRaw(t, staff.email, staff.password); r.status != http.StatusLocked {
		t.Fatalf("the password after the lock: %d %s, want 423", r.status, r.body)
	}
}

func TestE2E_Login_ChallengeExpiresAfterFiveWrongCodes(t *testing.T) {
	t.Parallel()
	f, w := mfaFixture(t, config.StaffMfaOptional)
	staff := f.registerStaff(t, false)
	secret := seedFactor(t, w, staff.personID)
	token := f.mfaChallenge(t, staff.email, staff.password, ports.ErrCodeMfaRequired)
	for i := range command.MfaChallengeAttempts {
		r := f.postJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: token, Code: "000000"})
		if errCodeOf(r) != ports.ErrCodeMfaCodeInvalid {
			t.Fatalf("wrong code %d: %d %s", i+1, r.status, r.body)
		}
	}
	r := f.postJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: token, Code: totpAt(t, secret, time.Now())})
	if r.status != http.StatusUnauthorized || errCodeOf(r) != ports.ErrCodeMfaChallengeExpired {
		t.Fatalf("a right code after five wrong ones: %d %s, want 401 mfa_challenge_expired", r.status, r.body)
	}
}

func TestE2E_Login_RecoveryCodeSignsInOnce(t *testing.T) {
	t.Parallel()
	f, _ := mfaFixture(t, config.StaffMfaRequired)
	staff := f.registerStaff(t, false)
	token := f.mfaChallenge(t, staff.email, staff.password, ports.ErrCodeMfaEnrolmentRequired)
	codes := f.confirmEnrolment(t, token, f.enrol(t, token).Secret).RecoveryCodes

	token = f.mfaChallenge(t, staff.email, staff.password, ports.ErrCodeMfaRequired)
	r := f.postJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: token, Code: codes[0]})
	f.wantStatus(t, "a recovery code", r, http.StatusOK)
	wantSecondFactorSession(t, decodeInto[ports.LoginResponse](t, r.body))

	token = f.mfaChallenge(t, staff.email, staff.password, ports.ErrCodeMfaRequired)
	r = f.postJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: token, Code: codes[0]})
	if r.status != http.StatusUnauthorized || errCodeOf(r) != ports.ErrCodeMfaCodeInvalid {
		t.Fatalf("the same recovery code again: %d %s, want 401 mfa_code_invalid", r.status, r.body)
	}
	if used := identitytest.CountUsedRecoveryCodes(t, f.Pool, staff.personID); used != 1 {
		t.Fatalf("%d recovery codes used, want 1", used)
	}
}

func TestE2E_Login_CompanyMemberIsNotAsked(t *testing.T) {
	t.Parallel()
	f, _ := mfaFixture(t, config.StaffMfaRequired)
	co := f.registerOnly(t, "plain")
	identitytest.ClearMustChangePassword(t, f.Pool, co.Email)
	r := f.loginRaw(t, co.Email, co.Password)
	f.wantStatus(t, "a company member's sign-in", r, http.StatusOK)
	amr, _ := tokenClaims(t, decodeInto[ports.LoginResponse](t, r.body).AccessToken)["amr"].([]any)
	if len(amr) != 1 || amr[0] != "pwd" {
		t.Fatalf("amr %v, want [pwd]", amr)
	}
}

// enrolledStaffToken enrols the staff member at sign-in (required mode) and answers the session's
// access token.
func (f e2eFixture) enrolledStaffToken(t *testing.T, staff staffMember) string {
	t.Helper()
	token := f.mfaChallenge(t, staff.email, staff.password, ports.ErrCodeMfaEnrolmentRequired)
	out := f.confirmEnrolment(t, token, f.enrol(t, token).Secret)
	if out.Session == nil {
		t.Fatalf("the staff owner's enrolment answered no session: %+v", out)
	}
	return out.Session.AccessToken
}

// memberJoinsStaff makes a member of company alpha staff too: the platform company adds the same
// email with the same password (a company may not add staff, but staff may add a company's member).
func (f e2eFixture) memberJoinsStaff(t *testing.T, staffToken string) (createdMember, string) {
	t.Helper()
	alpha := f.registerAndLogin(t, "alpha")
	m := f.createMember(t, alpha, "twoco")
	r := f.authedJSON(t, http.MethodPost, "/api/v1/users", staffToken,
		ports.CreateUserRequest{Email: m.email, Password: m.password, FirstName: "Two", LastName: "Companies"})
	f.wantStatus(t, "the platform adds alpha's member", r, http.StatusCreated)
	identitytest.ClearMustChangePassword(t, f.Pool, m.email)
	return m, alpha.TenantID
}

func TestE2E_Login_MfaThenCompanyChoice(t *testing.T) {
	t.Parallel()
	f, w := mfaFixture(t, config.StaffMfaOptional)
	two := f.activeInTwo(t)
	secret := seedFactor(t, w, two.person.personID)
	token := f.mfaChallenge(t, two.person.email, two.person.password, ports.ErrCodeMfaRequired)
	r := f.postJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: token, Code: totpAt(t, secret, time.Now())})
	if r.status != http.StatusForbidden || errCodeOf(r) != ports.ErrCodeCompanyChoiceRequired {
		t.Fatalf("the code of a person in two companies: %d %s, want 403 company_choice_required", r.status, r.body)
	}
	choice := decodeInto[ports.CompanyChoiceRequiredProblem](t, r.body)
	if len(choice.Companies) != 2 || choice.Companies[0].TenantID != two.b.TenantID || choice.Companies[1].TenantID != two.a.TenantID {
		t.Fatalf("companies %+v, want alpha then zeta", choice.Companies)
	}
	r = f.postJSON(t, "/api/v1/auth/login/company", ports.CompanyChoiceRequest{CompanyChoiceToken: choice.CompanyChoiceToken, MembershipID: two.person.membershipID})
	f.wantStatus(t, "choose zeta", r, http.StatusOK)
	wantSecondFactorSession(t, decodeInto[ports.LoginResponse](t, r.body))
}

// Review sec2 M-8 (round 2 item 6): a challenge is used once on the multi-company path too. Its right
// code opens no session there (it answers the company choice), yet a second good code on the same
// challenge (the authenticator's next step) is refused as a spent challenge and mints no second choice.
func TestE2E_Login_AMultiCompanyChallengeIsUsedOnce(t *testing.T) {
	t.Parallel()
	f, w := mfaFixture(t, config.StaffMfaOptional)
	two := f.activeInTwo(t)
	secret := seedFactor(t, w, two.person.personID)
	token := f.mfaChallenge(t, two.person.email, two.person.password, ports.ErrCodeMfaRequired)
	r := f.postJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: token, Code: totpAt(t, secret, time.Now())})
	if r.status != http.StatusForbidden || errCodeOf(r) != ports.ErrCodeCompanyChoiceRequired {
		t.Fatalf("the first code: %d %s, want 403 company_choice_required", r.status, r.body)
	}

	r = f.postJSON(t, "/api/v1/auth/login/mfa", ports.MfaCodeRequest{MfaToken: token, Code: totpAt(t, secret, time.Now().Add(30*time.Second))})
	if r.status != http.StatusUnauthorized || errCodeOf(r) != ports.ErrCodeMfaChallengeExpired {
		t.Fatalf("a second good code on the spent challenge: %d %s, want 401 mfa_challenge_expired", r.status, r.body)
	}
	if strings.Contains(string(r.body), "company_choice_token") {
		t.Fatalf("the spent challenge minted another company choice: %s", r.body)
	}
}

func TestE2E_Login_OptionalModeAsksOnlyEnrolled(t *testing.T) {
	t.Parallel()
	f, w := mfaFixture(t, config.StaffMfaOptional)
	staff := f.registerStaff(t, false)
	if r := f.loginRaw(t, staff.email, staff.password); r.status != http.StatusOK {
		t.Fatalf("an unenrolled staff member in optional: %d %s, want 200 (not asked)", r.status, r.body)
	}
	seedFactor(t, w, staff.personID)
	f.mfaChallenge(t, staff.email, staff.password, ports.ErrCodeMfaRequired)
}

func TestE2E_Login_EnrolThenCompanyChoiceKeepsCodes(t *testing.T) {
	t.Parallel()
	f, _ := mfaFixture(t, config.StaffMfaRequired)
	owner := f.registerStaff(t, false)
	m, alphaID := f.memberJoinsStaff(t, f.enrolledStaffToken(t, owner))
	token := f.mfaChallenge(t, m.email, m.password, ports.ErrCodeMfaEnrolmentRequired)
	out := f.confirmEnrolment(t, token, f.enrol(t, token).Secret)
	if len(out.RecoveryCodes) != mfa.RecoveryCodeCount || out.Session != nil || out.CompanyChoice == nil ||
		out.CompanyChoice.CompanyChoiceToken == "" || len(out.CompanyChoice.Companies) != 2 {
		t.Fatalf("confirmation %+v, want ten codes and a company choice of two", out)
	}
	if out.CompanyChoice.Companies[0].TenantID != alphaID || out.CompanyChoice.Companies[1].TenantID != owner.tenantID {
		t.Fatalf("companies %+v, want alpha then Platform", out.CompanyChoice.Companies)
	}
	r := f.postJSON(t, "/api/v1/auth/login/company", ports.CompanyChoiceRequest{CompanyChoiceToken: out.CompanyChoice.CompanyChoiceToken, MembershipID: m.membershipID})
	f.wantStatus(t, "choose alpha after enrolment", r, http.StatusOK)
	wantSecondFactorSession(t, decodeInto[ports.LoginResponse](t, r.body))
}

func TestE2E_Login_EnrolThenMustChangeKeepsCodes(t *testing.T) {
	t.Parallel()
	f, _ := mfaFixture(t, config.StaffMfaRequired)
	staff := f.registerStaff(t, true)
	token := f.mfaChallenge(t, staff.email, staff.password, ports.ErrCodeMfaEnrolmentRequired)
	out := f.confirmEnrolment(t, token, f.enrol(t, token).Secret)
	if len(out.RecoveryCodes) != mfa.RecoveryCodeCount || out.Session == nil || !out.Session.MustChangePassword {
		t.Fatalf("confirmation %+v, want ten codes and a session that must change its password", out)
	}
}

func TestE2E_Login_EnrolmentSameChallengeSameFactor(t *testing.T) {
	t.Parallel()
	f, _ := mfaFixture(t, config.StaffMfaRequired)
	staff := f.registerStaff(t, false)
	token := f.mfaChallenge(t, staff.email, staff.password, ports.ErrCodeMfaEnrolmentRequired)
	first, second := f.enrol(t, token), f.enrol(t, token)
	if first != second {
		t.Fatalf("two enrolment calls of one challenge: %+v then %+v, want the same factor", first, second)
	}
	f.confirmEnrolment(t, token, first.Secret)
}

func TestE2E_Login_EnrolmentNewChallengeRevokesTheOld(t *testing.T) {
	t.Parallel()
	f, _ := mfaFixture(t, config.StaffMfaRequired)
	staff := f.registerStaff(t, false)
	old := f.mfaChallenge(t, staff.email, staff.password, ports.ErrCodeMfaEnrolmentRequired)
	oldSecret := f.enrol(t, old).Secret
	token := f.mfaChallenge(t, staff.email, staff.password, ports.ErrCodeMfaEnrolmentRequired)
	s := f.enrol(t, token)
	if s.Secret == oldSecret {
		t.Fatal("a new challenge answered the earlier challenge's secret")
	}
	if live, revoked := identitytest.CountMfaFactors(t, f.Pool, staff.personID); revoked != 1 || live != 1 {
		t.Fatalf("%d revoked and %d live factors, want 1 and 1", revoked, live)
	}
	// The earlier challenge's factor is gone: its confirmation is refused.
	r := f.postJSON(t, "/api/v1/auth/login/mfa/enrolment/confirmation", ports.MfaCodeRequest{MfaToken: old, Code: totpAt(t, oldSecret, time.Now())})
	if r.status != http.StatusUnauthorized || errCodeOf(r) != ports.ErrCodeMfaChallengeExpired {
		t.Fatalf("the earlier challenge's confirmation: %d %s, want 401 mfa_challenge_expired", r.status, r.body)
	}
	out := f.confirmEnrolment(t, token, s.Secret)
	if !slices.ContainsFunc(out.RecoveryCodes, func(c string) bool { return len(c) == 11 }) {
		t.Fatalf("codes %v, want xxxxx-xxxxx", out.RecoveryCodes)
	}
}
