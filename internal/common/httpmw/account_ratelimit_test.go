package httpmw_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/httpmw"
	"github.com/leadkart/leadkart-go/internal/common/idempotency"
)

const signIn = "POST /login"

// slowLimit admits exactly burst requests inside a test: the refill never matters.
func slowLimit(burst int) httpmw.LimiterConfig {
	return httpmw.LimiterConfig{RatePerSecond: 0.0001, Burst: burst}
}

// accountChain is the public chain with a per-client ceiling and a per-(client,
// account) pair limit on POST /login, behind a trusted proxy at 127.0.0.1. The handler
// echoes the body it reads, or 400 when the body cannot be read.
func accountChain(t *testing.T, ceiling, pair httpmw.LimiterConfig) http.Handler {
	t.Helper()
	trusted, err := httpmw.ParseTrustedProxies("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	chain := httpmw.PublicChain(httpmw.PublicChainConfig{
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		IdempotencyStore:  idempotency.NewInMemoryStore(nil),
		Now:               time.Now,
		IPRateLimit:       slowLimit(1000),
		TrustedProxies:    trusted,
		RouteRateLimits:   httpmw.RouteRateLimits{signIn: ceiling},
		AccountRateLimits: httpmw.AccountRateLimits{signIn: pair},
		AccountKeyer:      httpmw.JSONEmailAccount(email.NewPseudonymizer([]byte("server-secret-server-secret-1234"), "leadkart/test/v1")),
	})
	return chain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(b)
	}))
}

func signInAs(ctx context.Context, h http.Handler, client, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/login", strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:9"
	r.Header.Set("X-Forwarded-For", client)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func loginBody(addr string) string {
	return `{"email":` + strconv.Quote(addr) + `,"password":"wrong"}`
}

// passed sends n requests and returns how many got past the limiters.
func passed(t *testing.T, h http.Handler, client, body string, n int) int {
	t.Helper()
	got := 0
	for range n {
		if w := signInAs(t.Context(), h, client, body); w.Code != http.StatusTooManyRequests {
			got++
		}
	}
	return got
}

// refusal sends one request and reports whether it is a 429 carrying Retry-After in
// whole seconds.
func refusal(t *testing.T, h http.Handler, client, body string) bool {
	t.Helper()
	w := signInAs(t.Context(), h, client, body)
	s, err := strconv.Atoi(w.Header().Get("Retry-After"))
	return w.Code == http.StatusTooManyRequests && err == nil && s >= 1
}

// The primary sign-in limit is per (client, account): one account from one client
// stops at the pair's burst, while a colleague behind the same address signing in
// as someone else, and the same account from another address, each have their own.
func TestAccountRateLimit_CountsEachClientAndAccountPair(t *testing.T) {
	t.Parallel()
	h := accountChain(t, slowLimit(100), slowLimit(3))
	const office = "198.51.100.1"
	if got := passed(t, h, office, loginBody("alice@example.com"), 3); got != 3 {
		t.Fatalf("alice from the office: %d of 3 passed", got)
	}
	if !refusal(t, h, office, loginBody("alice@example.com")) {
		t.Fatal("alice's fourth try from the office was not a 429 with Retry-After")
	}
	if got := passed(t, h, office, loginBody("bob@example.com"), 3); got != 3 {
		t.Fatalf("bob behind the same address: %d of 3 passed", got)
	}
	if got := passed(t, h, "198.51.100.2", loginBody("alice@example.com"), 3); got != 3 {
		t.Fatalf("alice from another address: %d of 3 passed", got)
	}
}

// One account from many addresses is never refused by the pair limit: each address
// has its own pair, and the account lockout is what counts the account as a whole.
func TestAccountRateLimit_OneAccountFromManyClients(t *testing.T) {
	t.Parallel()
	h := accountChain(t, slowLimit(100), slowLimit(2))
	for i := range 20 {
		client := "198.51.100." + strconv.Itoa(10+i)
		if got := passed(t, h, client, loginBody("alice@example.com"), 2); got != 2 {
			t.Fatalf("alice from %s: %d of 2 passed", client, got)
		}
	}
}

// Many accounts from one address meet the per-client ceiling (credential stuffing),
// however many pairs are still fresh.
func TestAccountRateLimit_ManyAccountsFromOneClientMeetTheCeiling(t *testing.T) {
	t.Parallel()
	h := accountChain(t, slowLimit(5), slowLimit(3))
	for i := range 5 {
		if got := passed(t, h, "198.51.100.1", loginBody("user"+strconv.Itoa(i)+"@example.com"), 1); got != 1 {
			t.Fatalf("account %d from one address was refused under the ceiling", i)
		}
	}
	if !refusal(t, h, "198.51.100.1", loginBody("fresh@example.com")) {
		t.Fatal("a sixth account from the same address was not refused by the ceiling")
	}
	if got := passed(t, h, "198.51.100.2", loginBody("fresh@example.com"), 1); got != 1 {
		t.Fatal("another address shares the ceiling")
	}
}

// The pair limit never asks whether an account exists, and treats what does not parse
// as an address like what does: every input has its own pair with the same budget,
// so neither a 429 nor its timing tells an unknown account, or an invalid address,
// from a known one. Spellings of one address are one pair.
func TestAccountRateLimit_EveryInputIsCountedAlike(t *testing.T) {
	t.Parallel()
	h := accountChain(t, slowLimit(100), slowLimit(2))
	for _, typed := range []string{"nobody-ever@example.com", "not-an-address", "", "a b@c"} {
		if got := passed(t, h, "198.51.100.1", loginBody(typed), 2); got != 2 {
			t.Errorf("%q: %d of 2 passed", typed, got)
		}
		if !refusal(t, h, "198.51.100.1", loginBody(typed)) {
			t.Errorf("%q: the third try was not refused", typed)
		}
	}
	got := passed(t, h, "198.51.100.3", loginBody("carol@example.com"), 1) + passed(t, h, "198.51.100.3", loginBody(" Carol@Example.COM"), 1)
	if got != 2 {
		t.Fatalf("two spellings of carol: %d of 2 passed", got)
	}
	if !refusal(t, h, "198.51.100.3", loginBody("CAROL@example.com")) {
		t.Fatal("a third spelling of one address has its own pair")
	}
}

// A body the route cannot parse names no account: only the per-client ceiling counts
// it, and the handler still reads it (and fails) exactly as it would have.
func TestAccountRateLimit_AMalformedBodyMeetsTheCeilingOnly(t *testing.T) {
	t.Parallel()
	for _, body := range []string{`not json`, `{"email":5}`, `[1,2]`, `{"email":"alice@example.com"`} {
		t.Run(body, func(t *testing.T) {
			t.Parallel()
			h := accountChain(t, slowLimit(4), slowLimit(1))
			for i := 1; i <= 4; i++ {
				w := signInAs(t.Context(), h, "198.51.100.1", body)
				if w.Code != http.StatusOK || w.Body.String() != body {
					t.Fatalf("request %d = %d %q, want the handler to read the body unchanged", i, w.Code, w.Body.String())
				}
			}
			if !refusal(t, h, "198.51.100.1", body) {
				t.Fatal("the fifth malformed body was not refused by the ceiling")
			}
		})
	}
}

// Reading the account does not consume the body: the handler reads every byte the
// client sent, trailing data included, and a body over the cap still fails the
// handler's read as the body limit makes it.
func TestAccountRateLimit_TheHandlerReadsTheWholeBody(t *testing.T) {
	t.Parallel()
	h := accountChain(t, slowLimit(100), slowLimit(100))
	for _, body := range []string{
		loginBody("alice@example.com"),
		loginBody("alice@example.com") + ` trailing`,
		`{"email":"alice@example.com","pad":"` + strings.Repeat("x", 64<<10) + `"}`,
	} {
		if w := signInAs(t.Context(), h, "198.51.100.1", body); w.Code != http.StatusOK || w.Body.String() != body {
			t.Fatalf("handler read %d bytes (status %d), want the %d sent", w.Body.Len(), w.Code, len(body))
		}
	}
	huge := `{"email":"alice@example.com","pad":"` + strings.Repeat("x", httpmw.DefaultMaxBodyBytes) + `"}`
	if w := signInAs(t.Context(), h, "198.51.100.1", huge); w.Code != http.StatusBadRequest {
		t.Fatalf("a body over the cap = %d, want the handler's read to fail (400)", w.Code)
	}
}

// The pair map is bounded like every limiter's. When it is full, a new pair is not
// refused (a botnet holding it full would otherwise refuse every new sign-in): the
// request falls back to the ceiling, and the account lockout still counts it. Tracked
// pairs keep their buckets.
func TestAccountRateLimit_AFullPairMapFallsBackToTheCeiling(t *testing.T) {
	t.Parallel()
	pair := slowLimit(1)
	pair.MaxKeys = 1
	h := accountChain(t, slowLimit(100), pair)
	if got := passed(t, h, "198.51.100.1", loginBody("alice@example.com"), 1); got != 1 {
		t.Fatal("alice's first try was refused")
	}
	if !refusal(t, h, "198.51.100.1", loginBody("alice@example.com")) {
		t.Fatal("alice's tracked pair lost its bucket")
	}
	if got := passed(t, h, "198.51.100.1", loginBody("bob@example.com"), 3); got != 3 {
		t.Fatalf("bob's untracked pair at the cap: %d of 3 passed, want all (the ceiling counts them)", got)
	}
}

// At the cap, the victim's pair already tracked from one address still meets its own
// limit, while a new pair for the same victim from another address is bounded by that
// address's ceiling only (review LLR-M6).
func TestAccountRateLimit_AtTheCapATrackedVictimPairStillLimitsAndANewOneMeetsTheCeiling(t *testing.T) {
	t.Parallel()
	pair := slowLimit(1)
	pair.MaxKeys = 1
	h := accountChain(t, slowLimit(3), pair)
	victim := loginBody("victim@example.com")
	if got := passed(t, h, "198.51.100.1", victim, 1); got != 1 {
		t.Fatal("the victim's first try from the first address was refused")
	}
	if !refusal(t, h, "198.51.100.1", victim) {
		t.Fatal("the victim's tracked pair at the cap was not refused by its own limit")
	}
	if got := passed(t, h, "198.51.100.2", victim, 3); got != 3 {
		t.Fatalf("the victim from a second address at the cap: %d of 3 passed, want the ceiling's 3", got)
	}
	if !refusal(t, h, "198.51.100.2", victim) {
		t.Fatal("the victim's untracked pair from the second address passed its address's ceiling")
	}
}

func TestPublicChain_RefusesAnAccountLimitWithoutItsKeyerOrCeiling(t *testing.T) {
	t.Parallel()
	base := func() httpmw.PublicChainConfig {
		return httpmw.PublicChainConfig{
			Logger:           slog.New(slog.NewTextHandler(io.Discard, nil)),
			IdempotencyStore: idempotency.NewInMemoryStore(nil),
			Now:              time.Now,
			IPRateLimit:      slowLimit(10),
		}
	}
	keyer := httpmw.JSONEmailAccount(email.NewPseudonymizer([]byte("secret"), "label"))
	for name, mutate := range map[string]func(*httpmw.PublicChainConfig){
		"no keyer": func(c *httpmw.PublicChainConfig) {
			c.RouteRateLimits = httpmw.RouteRateLimits{signIn: slowLimit(5)}
			c.AccountRateLimits = httpmw.AccountRateLimits{signIn: slowLimit(2)}
		},
		"a keyer without limits": func(c *httpmw.PublicChainConfig) {
			c.RouteRateLimits = httpmw.RouteRateLimits{signIn: slowLimit(5)}
			c.AccountKeyer = keyer
		},
		"no ceiling": func(c *httpmw.PublicChainConfig) {
			c.AccountRateLimits = httpmw.AccountRateLimits{signIn: slowLimit(2)}
			c.AccountKeyer = keyer
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := base()
			mutate(&c)
			defer func() {
				if recover() == nil {
					t.Fatal("want a panic")
				}
			}()
			httpmw.PublicChain(c)
		})
	}
}
