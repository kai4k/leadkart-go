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
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// Re-review 4 R4: every route that spends an attempt budget answers 429 with Retry-After through
// the production wiring, once the acting person's burst is spent. A limiter dropped from (or
// swapped in) cmd/api's wiring of a route fails its subtest: the handlers cannot be built
// without a budget, and this proves the one built is the one config sizes.
func TestE2E_AccountRecovery_EveryBudgetedRouteAnswers429WithRetryAfter(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	w := newRecoveryWorld(t, f, "acrbudgets")
	defaults := config.Defaults().RateLimit

	// overBudget calls the route burst times (each within the budget: want) and once more: 429
	// rate_limited with Retry-After. Each subtest acts as its own person, so the budgets are
	// not shared and the subtests run in parallel.
	overBudget := func(t *testing.T, burst int, want int, call func(i int) httpResp) {
		t.Helper()
		for i := range burst {
			if r := call(i); r.status != want {
				t.Fatalf("call %d of the burst of %d: %d %s, want %d", i+1, burst, r.status, r.body, want)
			}
		}
		over := call(burst)
		f.wantForbidden(t, "the call over the budget", over, http.StatusTooManyRequests, ports.ErrCodeRateLimited)
		if over.header.Get("Retry-After") == "" {
			t.Fatal("a 429 without Retry-After")
		}
	}

	t.Run("PlatformResetPassword", func(t *testing.T) {
		t.Parallel()
		op := f.mintPlatformToken(t, "")
		overBudget(t, defaults.AdminPasswordReset.Burst, http.StatusCreated, func(int) httpResp {
			return f.authedJSON(t, http.MethodPost, "/api/v1/platform/persons/"+w.hr.personID+"/password-resets", op, nil)
		})
	})
	t.Run("ChangePersonEmail", func(t *testing.T) {
		t.Parallel()
		op := f.mintPlatformToken(t, "")
		overBudget(t, defaults.EmailChange.Burst, http.StatusOK, func(int) httpResp {
			return f.authedJSON(t, http.MethodPut, "/api/v1/platform/persons/"+w.admin2.personID+"/email", op,
				ports.ChangeUserEmailRequest{Email: freshAddress("budgetstaff")})
		})
	})
	t.Run("ChangeUserEmail", func(t *testing.T) {
		t.Parallel()
		overBudget(t, defaults.EmailChange.Burst, http.StatusOK, func(int) httpResp {
			return f.authedJSON(t, http.MethodPut, "/api/v1/users/"+w.exec2.membershipID+"/email", w.adminTok,
				ports.ChangeUserEmailRequest{Email: freshAddress("budgetadmin")})
		})
	})
	t.Run("CreateEmailChangeRequest", func(t *testing.T) {
		t.Parallel()
		overBudget(t, defaults.EmailChange.Burst, http.StatusCreated, func(int) httpResp {
			return f.authedJSON(t, http.MethodPost, "/api/v1/email-change-requests", w.execTok,
				ports.CreateEmailChangeRequestRequest{NewEmail: freshAddress("budgetown"), Reason: "My work address changed"})
		})
	})
}
