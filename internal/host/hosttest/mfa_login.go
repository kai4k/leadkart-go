//go:build integration

package hosttest

import (
	"encoding/base32"
	"net/http"
	"testing"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/host"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// mfaFixture is the chain fixture in the given staff MFA mode, with a generous MFA budget (the
// lockout tests send more codes than one person's per-minute budget allows).
func MfaFixture(t *testing.T, mode string) (HTTPFixture, host.IdentityWiring) {
	t.Helper()
	return NewHTTPChainFixture(t, func(c *config.AppConfig) {
		c.Identity.StaffMfa = mode
		c.RateLimit.Mfa = config.RouteLimit{PerMinute: 6000, Burst: 1000}
	})
}

// staffMember is a person Active in the platform company (registered through the command, as
// cmd/bootstrap does), with a password they sign in with.
type staffMember struct {
	TenantID, PersonID, membershipID, Email, Password string
}

// registerStaff onboards the platform company and its owner; mustChange keeps the owner's
// temporary-credential flag (cleared otherwise).
func (f HTTPFixture) RegisterStaff(t *testing.T, mustChange bool) staffMember {
	t.Helper()
	sl, err := slug.New(tenancy.PlatformSlug)
	if err != nil {
		t.Fatalf("slug: %v", err)
	}
	suffix := ids.NewV7().String()[28:]
	addr, err := email.New("staff-" + suffix + "@http.test")
	if err != nil {
		t.Fatalf("email: %v", err)
	}
	password := "Correct-Horse-Battery-9!" + suffix
	out, err := f.App.Commands.RegisterTenant.Handle(t.Context(), command.RegisterTenantCommand{
		Slug: sl, LegalName: "Platform Pvt Ltd", DisplayName: "Platform",
		AdminEmail: addr, AdminPassword: password, AdminFirstName: "Staff", AdminLastName: "Member",
	})
	if err != nil {
		t.Fatalf("register the platform company: %v", err)
	}
	if !mustChange {
		identitytest.ClearMustChangePassword(t, f.Pool, addr.String())
	}
	return staffMember{TenantID: string(out.TenantID), PersonID: string(out.PersonID), membershipID: string(out.MembershipID), Email: addr.String(), Password: password}
}

// login posts the password and answers the raw response.
func (f HTTPFixture) LoginRaw(t *testing.T, addr, password string) HttpResp {
	t.Helper()
	return f.PostJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: addr, Password: password, DeviceLabel: "http"})
}

// mfaChallenge signs in and wants the 403 code (mfa_required or mfa_enrolment_required) with a token.
func (f HTTPFixture) MfaChallenge(t *testing.T, addr, password, code string) string {
	t.Helper()
	r := f.LoginRaw(t, addr, password)
	if r.Status != http.StatusForbidden || ErrCodeOf(r) != code {
		t.Fatalf("login: %d %s, want 403 %s", r.Status, r.Body, code)
	}
	p := DecodeInto[ports.MfaChallengeProblem](t, r.Body)
	if p.MfaToken == "" || p.ExpiresAt.IsZero() {
		t.Fatalf("challenge %+v without a token or expiry", p)
	}
	return p.MfaToken
}

// enrol starts the enrolment of a challenge and answers the secret.
func (f HTTPFixture) Enrol(t *testing.T, token string) ports.MfaSecretResponse {
	t.Helper()
	r := f.PostJSON(t, "/api/v1/auth/login/mfa/enrolment", ports.MfaTokenRequest{MfaToken: token})
	f.WantStatus(t, "enrolment", r, http.StatusOK)
	s := DecodeInto[ports.MfaSecretResponse](t, r.Body)
	if s.Secret == "" || s.OTPAuthURI == "" {
		t.Fatalf("enrolment %+v without a secret or URI", s)
	}
	return s
}

// totpAt is the authenticator's code for the base32 secret at at.
func TotpAt(t *testing.T, secret string, at time.Time) string {
	t.Helper()
	code, err := totp.GenerateCodeCustom(secret, at, totp.ValidateOpts{Period: 30, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
	if err != nil {
		t.Fatalf("totp: %v", err)
	}
	return code
}

// confirmEnrolment confirms with the current code and wants the 200.
func (f HTTPFixture) ConfirmEnrolment(t *testing.T, token, secret string) ports.MfaEnrolmentConfirmationResponse {
	t.Helper()
	r := f.PostJSON(t, "/api/v1/auth/login/mfa/enrolment/confirmation", ports.MfaCodeRequest{MfaToken: token, Code: TotpAt(t, secret, time.Now())})
	f.WantStatus(t, "enrolment confirmation", r, http.StatusOK)
	return DecodeInto[ports.MfaEnrolmentConfirmationResponse](t, r.Body)
}

// seedFactor gives the person a confirmed factor (its step used a minute ago, so the current code
// is good) and answers its base32 secret.
func SeedFactor(t *testing.T, w host.IdentityWiring, personID string) string {
	t.Helper()
	secret := []byte("0123456789abcdefghij")
	past := time.Now().Add(-time.Minute)
	f, err := mfa.NewFactor(ids.NewV7().String(), personID, "", secret, w.MfaBox, past)
	if err != nil {
		t.Fatalf("new factor: %v", err)
	}
	b32 := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(secret)
	if err := f.Confirm(TotpAt(t, b32, past), w.MfaBox, past); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if err := w.MfaFactors.Add(t.Context(), f); err != nil {
		t.Fatalf("add factor: %v", err)
	}
	return b32
}

// wantSecondFactorSession checks a session answer: tokens present and amr ["pwd","otp"].
func WantSecondFactorSession(t *testing.T, s ports.LoginResponse) {
	t.Helper()
	if s.AccessToken == "" || s.RefreshToken == "" {
		t.Fatalf("session %+v without tokens", s)
	}
	amr, _ := TokenClaims(t, s.AccessToken)["amr"].([]any)
	if len(amr) != 2 || amr[0] != "pwd" || amr[1] != "otp" {
		t.Fatalf("amr %v, want [pwd otp]", amr)
	}
}

// enrolledStaffToken enrols the staff member at sign-in (required mode) and answers the session's
// access token.
func (f HTTPFixture) EnrolledStaffToken(t *testing.T, staff staffMember) string {
	t.Helper()
	token := f.MfaChallenge(t, staff.Email, staff.Password, ports.ErrCodeMfaEnrolmentRequired)
	out := f.ConfirmEnrolment(t, token, f.Enrol(t, token).Secret)
	if out.Session == nil {
		t.Fatalf("the staff owner's enrolment answered no session: %+v", out)
	}
	return out.Session.AccessToken
}

// memberJoinsStaff makes a member of company alpha staff too: the platform company adds the same
// email with the same password (a company may not add staff, but staff may add a company's member).
func (f HTTPFixture) MemberJoinsStaff(t *testing.T, staffToken string) (CreatedMember, string) {
	t.Helper()
	alpha := f.RegisterAndLogin(t, "alpha")
	m := f.CreateMember(t, alpha, "twoco")
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users", staffToken,
		ports.CreateUserRequest{Email: m.Email, Password: m.Password, FirstName: "Two", LastName: "Companies"})
	f.WantStatus(t, "the platform adds alpha's member", r, http.StatusCreated)
	identitytest.ClearMustChangePassword(t, f.Pool, m.Email)
	return m, alpha.TenantID
}
