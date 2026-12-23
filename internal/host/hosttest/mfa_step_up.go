//go:build integration

package hosttest

import (
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

const ScopeReason = "support ticket 4412"

// enrolledStaff enrols a platform member at sign-in (required mode) and answers the session and the
// factor's secret.
func (f HTTPFixture) EnrolledStaff(t *testing.T) (staffMember, ports.LoginResponse, string) {
	t.Helper()
	staff := f.RegisterStaff(t, false)
	token := f.MfaChallenge(t, staff.Email, staff.Password, ports.ErrCodeMfaEnrolmentRequired)
	secret := f.Enrol(t, token).Secret
	out := f.ConfirmEnrolment(t, token, secret)
	if out.Session == nil {
		t.Fatalf("enrolment answered no session: %+v", out)
	}
	return staff, *out.Session, secret
}

// stepUp steps up with the authenticator's next code (the sign-in spent the current one) and
// answers the new access token.
func (f HTTPFixture) StepUp(t *testing.T, access, secret string) string {
	t.Helper()
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/auth/step-up", access,
		ports.MfaCodeOnlyRequest{Code: TotpAt(t, secret, time.Now().Add(30*time.Second))})
	f.WantStatus(t, "step-up", r, http.StatusOK)
	out := DecodeInto[ports.StepUpResponse](t, r.Body)
	if out.AccessToken == "" || out.TokenType != "Bearer" {
		t.Fatalf("step-up answer %+v", out)
	}
	return out.AccessToken
}

func (f HTTPFixture) StartImpersonation(t *testing.T, access, tenantID string) HttpResp {
	t.Helper()
	return f.AuthedJSON(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", access,
		ports.CreateImpersonationSessionRequest{TargetTenantID: tenantID, Reason: ScopeReason, DurationMinutes: 30})
}

func (f HTTPFixture) ScopedUsers(t *testing.T, access, tenantID string) HttpResp {
	t.Helper()
	return f.DoWithHeaders(t, http.MethodGet, "/api/v1/users", access, nil,
		map[string]string{"X-Tenant-Id": tenantID, "X-Tenant-Scope-Reason": ScopeReason})
}
