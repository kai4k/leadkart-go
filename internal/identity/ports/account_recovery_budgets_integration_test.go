//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); no goroutines.
//
// arch-test:no-synctest — HTTP round trips and Postgres on the injected clock; no
// time-dependent logic of the test's own.

package ports_test

import (
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// Re-review 4 R4: every route that spends an attempt budget answers 429 with Retry-After through
// the production wiring, once the acting person's burst is spent. A limiter dropped from (or
// swapped in) cmd/api's wiring of a route fails its subtest: the handlers cannot be built
// without a budget, and this proves the one built is the one config sizes.
func TestHTTP_AccountRecovery_EveryBudgetedRouteAnswers429WithRetryAfter(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	w := hosttest.NewRecoveryWorld(t, f, "acrbudgets")
	defaults := config.Defaults().RateLimit

	// overBudget calls the route burst times (each within the budget: want) and once more: 429
	// rate_limited with Retry-After. Each subtest acts as its own person, so the budgets are
	// not shared and the subtests run in parallel.
	overBudget := func(t *testing.T, burst int, want int, call func(i int) hosttest.HttpResp) {
		t.Helper()
		for i := range burst {
			if r := call(i); r.Status != want {
				t.Fatalf("call %d of the burst of %d: %d %s, want %d", i+1, burst, r.Status, r.Body, want)
			}
		}
		over := call(burst)
		f.WantForbidden(t, "the call over the budget", over, http.StatusTooManyRequests, ports.ErrCodeRateLimited)
		if over.Header.Get("Retry-After") == "" {
			t.Fatal("a 429 without Retry-After")
		}
	}

	t.Run("PlatformResetPassword", func(t *testing.T) {
		t.Parallel()
		op := f.MintPlatformToken(t, "")
		overBudget(t, defaults.AdminPasswordReset.Burst, http.StatusCreated, func(int) hosttest.HttpResp {
			return f.AuthedJSON(t, http.MethodPost, "/api/v1/platform/persons/"+w.Hr.PersonID+"/password-resets", op, nil)
		})
	})
	t.Run("ChangePersonEmail", func(t *testing.T) {
		t.Parallel()
		op := f.MintPlatformToken(t, "")
		overBudget(t, defaults.EmailChange.Burst, http.StatusOK, func(int) hosttest.HttpResp {
			return f.AuthedJSON(t, http.MethodPut, "/api/v1/platform/persons/"+w.Admin2.PersonID+"/email", op,
				ports.ChangeUserEmailRequest{Email: hosttest.FreshAddress("budgetstaff")})
		})
	})
	t.Run("ChangeUserEmail", func(t *testing.T) {
		t.Parallel()
		overBudget(t, defaults.EmailChange.Burst, http.StatusOK, func(int) hosttest.HttpResp {
			return f.AuthedJSON(t, http.MethodPut, "/api/v1/users/"+w.Exec2.MembershipID+"/email", w.AdminTok,
				ports.ChangeUserEmailRequest{Email: hosttest.FreshAddress("budgetadmin")})
		})
	})
	t.Run("CreateEmailChangeRequest", func(t *testing.T) {
		t.Parallel()
		overBudget(t, defaults.EmailChange.Burst, http.StatusCreated, func(int) hosttest.HttpResp {
			return f.AuthedJSON(t, http.MethodPost, "/api/v1/email-change-requests", w.ExecTok,
				ports.CreateEmailChangeRequestRequest{NewEmail: hosttest.FreshAddress("budgetown"), Reason: "My work address changed"})
		})
	})
}
