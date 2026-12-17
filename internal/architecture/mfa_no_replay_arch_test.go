package architecture_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/idempotency"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// TestArch_MfaRoutesHaveNoReplayCapture pins pre-flight F-S5 (production lane Task 15): the answers
// of the second-factor routes hold a TOTP secret, recovery codes or tokens, and the idempotency
// store keeps a replayed answer in plain for good, so no X-Command-Id capture may wrap them. Every
// MFA route the spec documents under /api/v1/auth/ must be ineligible for the caller keyer even
// with a valid token; the staff reset (/platform/persons/{personId}/mfa-resets, which answers the
// person) is the one MFA write that replays.
//
// arch-test:no-negative-fixture (it reads the live spec and the live keyer; a fixture tree has no keyer)
func TestArch_MfaRoutesHaveNoReplayCapture(t *testing.T) {
	t.Parallel()
	keyer := authn.IdempotencyCallerKeyer(anyTokenVerifier{})
	doc := loadSpec(t)
	paths, _ := doc["paths"].(map[string]any)
	var mfaRoutes int
	for path := range paths {
		isMfa := strings.Contains(path, "/mfa") || strings.HasSuffix(path, "/step-up")
		if !isMfa {
			continue
		}
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, strings.ReplaceAll(path, "{personId}", "0190a000-0000-7000-8000-0000000000a1"), nil)
		r.Header.Set("Authorization", "Bearer tok")
		got := keyer(r)
		if strings.HasSuffix(path, "/mfa-resets") {
			if got == idempotency.Ineligible {
				t.Errorf("%s: the staff reset must replay through X-Command-Id", path)
			}
			continue
		}
		mfaRoutes++
		if got != idempotency.Ineligible {
			t.Errorf("%s: an MFA route is captured for replay; its answer holds a secret (pre-flight F-S5)", path)
		}
	}
	if mfaRoutes < 8 {
		t.Fatalf("found %d MFA routes in the spec, want the 3 sign-in, step-up and 4 self-service routes", mfaRoutes)
	}
}

// anyTokenVerifier accepts every token as a member of one company, so only the route decides.
type anyTokenVerifier struct{}

func (anyTokenVerifier) Verify(string) (*jwt.Claims, error) {
	c := &jwt.Claims{TenantID: "0190a000-0000-7000-8000-0000000000b1", MembershipID: "0190a000-0000-7000-8000-0000000000c1"}
	c.Subject = "0190a000-0000-7000-8000-0000000000d1"
	return c, nil
}
