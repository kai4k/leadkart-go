package authn_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/stepup"
	"github.com/leadkart/leadkart-go/internal/common/tokenclaims"
)

// TestTenantScope_StepUpWindow pins the scope gate of the staff two-step sign-in (spec call 9):
// every request an operator runs in another company, through the header or the path door, needs a
// step-up in the last [stepup.StepUpLastsFor] when the operator holds a second factor (the token's amr)
// or the stored guard says they hold a live factor (round 2 item 3: a token signed in before the factor
// lacks otp in its amr), or the mode is required. The operator's own company never asks.
func TestTenantScope_StepUpWindow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	operator := func(amr []string, stepUp time.Duration) *tokenclaims.Claims {
		c := reasonOperator()
		c.Amr = amr
		if stepUp > 0 {
			c.StepUpAt = now.Add(-stepUp).Unix()
		}
		return c
	}
	otp := []string{tokenclaims.AmrPassword, tokenclaims.AmrOTP}
	pwd := []string{tokenclaims.AmrPassword}
	cases := []struct {
		name     string
		required bool
		claims   *tokenclaims.Claims
		tenant   string
		want     int
		held     bool // the stored guard: the operator holds a live factor
	}{
		{"another company, stepped up 7h59m ago", true, operator(otp, 7*time.Hour+59*time.Minute), tenantB, 200, false},
		{"another company, stepped up 8h ago", true, operator(otp, stepup.StepUpLastsFor), tenantB, 403, false},
		{"own company with no step-up", true, operator(otp, 0), tenantA, 200, false},
		{"optional, no factor", false, operator(pwd, 0), tenantB, 200, false},
		{"required, no factor", true, operator(pwd, 0), tenantB, 403, false},
		{"optional, a factor and no step-up", false, operator(otp, 0), tenantB, 403, false},
		{"optional, a live factor, a token without otp, no step-up", false, operator(pwd, 0), tenantB, 403, true},
		{"optional, a live factor, a token without otp, stepped up 1h ago", false, operator(pwd, time.Hour), tenantB, 200, true},
		{"optional, a live factor, own company", false, operator(pwd, 0), tenantA, 200, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, door := range []string{"header", "path"} {
				rec := httptest.NewRecorder()
				stepUpChain(tc.claims, tc.required, heldBy(tc.claims, tc.held), now, door).ServeHTTP(rec, stepUpReq(t, tc.tenant, door))
				if rec.Code != tc.want {
					t.Fatalf("%s door: status %d want %d body %s", door, rec.Code, tc.want, rec.Body.String())
				}
				if tc.want == 403 && !strings.Contains(rec.Body.String(), `"step_up_required"`) {
					t.Fatalf("%s door: body %s, want step_up_required", door, rec.Body.String())
				}
				if rec.Header().Get("WWW-Authenticate") != "" {
					t.Fatalf("%s door: a step-up refusal must not ask the BFF to refresh", door)
				}
			}
		})
	}
}

func stepUpChain(c *tokenclaims.Claims, required bool, holds authn.SecondFactorHeld, now time.Time, door string) http.Handler {
	v := &fakeVerifier{claims: withFreshness(c)}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	var gate http.Handler
	if door == "path" {
		gate = authn.RequireTenantPermission(v, alwaysFresh{}, "tenantId", "platform.tenants.view")(ok)
	} else {
		gate = authn.RequireFreshStamp(v, alwaysFresh{})(ok)
	}
	return authn.TenantScope(fakeTenants{tenantA: true, tenantB: true}.Lookup, log,
		authn.WithStepUpWindow(required, func() time.Time { return now }, holds))(gate)
}

func stepUpReq(t *testing.T, tenant, door string) *http.Request {
	t.Helper()
	r := newRequest(t, "Bearer tok")
	r.Header.Set(authn.TenantScopeReasonHeader, "support ticket 4412")
	if door == "path" {
		r.Pattern = "GET /api/v1/tenants/{tenantId}/audit/events"
		r.SetPathValue("tenantId", tenant)
		return r
	}
	r.Pattern = "GET /api/v1/users"
	r.Header.Set(authn.TenantScopeHeader, tenant)
	return r
}

// heldBy is the session guard of c's operator: it holds a live factor when held.
func heldBy(c *tokenclaims.Claims, held bool) authn.SecondFactorHeld {
	return func(_ context.Context, person string) (bool, error) { return held && person == c.Subject, nil }
}

// A session guard that cannot answer whether the operator holds a factor asks for the step-up
// (fail closed), on both doors.
func TestTenantScope_StepUpWindow_AGuardThatCannotAnswerAsks(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	c := reasonOperator()
	c.Amr = []string{tokenclaims.AmrPassword}
	broken := func(context.Context, string) (bool, error) { return false, errors.New("cache down") }
	for _, door := range []string{"header", "path"} {
		rec := httptest.NewRecorder()
		stepUpChain(c, false, broken, now, door).ServeHTTP(rec, stepUpReq(t, tenantB, door))
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"step_up_required"`) {
			t.Fatalf("%s door: status %d body %s, want 403 step_up_required", door, rec.Code, rec.Body.String())
		}
	}
}
