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

const (
	signIn     = "POST /login"
	tokenRoute = "POST /refresh"
)

// slowLimit admits exactly burst requests inside a test: the refill never matters.
func slowLimit(burst int) httpmw.LimiterConfig {
	return httpmw.LimiterConfig{RatePerSecond: 0.0001, Burst: burst}
}

// accountChain is the public chain with a per-person limit on POST /login and POST
// /refresh limited per person by its handler, behind a trusted proxy at 127.0.0.1. The
// global per-address limit is global. The handler echoes the body it reads, or 400 when
// the body cannot be read.
func accountChain(t *testing.T, global, person httpmw.LimiterConfig) http.Handler {
	t.Helper()
	trusted, err := httpmw.ParseTrustedProxies("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	chain := httpmw.PublicChain(httpmw.PublicChainConfig{
		Logger:              slog.New(slog.NewTextHandler(io.Discard, nil)),
		IdempotencyStore:    idempotency.NewInMemoryStore(nil),
		Now:                 time.Now,
		IPRateLimit:         global,
		TrustedProxies:      trusted,
		AccountRateLimits:   httpmw.AccountRateLimits{signIn: person},
		AccountKeyer:        httpmw.JSONEmailAccount(email.NewPseudonymizer([]byte("server-secret-server-secret-1234"), "leadkart/test/v1")),
		PersonLimitedRoutes: []string{tokenRoute},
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

func send(ctx context.Context, h http.Handler, path, client, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, path, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:9"
	r.Header.Set("X-Forwarded-For", client)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func signInAs(ctx context.Context, h http.Handler, client, body string) *httptest.ResponseRecorder {
	return send(ctx, h, "/login", client, body)
}

func loginBody(addr string) string {
	return `{"email":` + strconv.Quote(addr) + `,"password":"wrong"}`
}

// passed sends n requests to path and returns how many got past the limiters.
func passedOn(t *testing.T, h http.Handler, path, client, body string, n int) int {
	t.Helper()
	got := 0
	for range n {
		if w := send(t.Context(), h, path, client, body); w.Code != http.StatusTooManyRequests {
			got++
		}
	}
	return got
}

func passed(t *testing.T, h http.Handler, client, body string, n int) int {
	t.Helper()
	return passedOn(t, h, "/login", client, body, n)
}

// refusal sends one request and reports whether it is a 429 carrying Retry-After in
// whole seconds.
func refusal(t *testing.T, h http.Handler, client, body string) bool {
	t.Helper()
	w := signInAs(t.Context(), h, client, body)
	s, err := strconv.Atoi(w.Header().Get("Retry-After"))
	return w.Code == http.StatusTooManyRequests && err == nil && s >= 1
}

// The sign-in limit is per person, whatever the address (owner decision 2026-11-29):
// one account stops at its burst from every address together, while a colleague behind
// the same address has a budget of their own.
func TestAccountRateLimit_CountsEachPersonFromEveryAddress(t *testing.T) {
	t.Parallel()
	h := accountChain(t, slowLimit(1000), slowLimit(3))
	const office = "198.51.100.1"
	if got := passed(t, h, office, loginBody("alice@example.com"), 2); got != 2 {
		t.Fatalf("alice from the office: %d of 2 passed", got)
	}
	if got := passed(t, h, "198.51.100.2", loginBody("alice@example.com"), 1); got != 1 {
		t.Fatal("alice's third try, from another address, was refused under her burst")
	}
	if !refusal(t, h, "198.51.100.3", loginBody("alice@example.com")) {
		t.Fatal("alice's fourth try, from a third address, was not a 429 with Retry-After")
	}
	if got := passed(t, h, office, loginBody("bob@example.com"), 3); got != 3 {
		t.Fatalf("bob behind the same address: %d of 3 passed", got)
	}
}

// No address limit counts the sign-in route: an office (or a carrier's shared address)
// signs in any number of people, each meeting only their own budget. The global
// per-address limiter, which still holds every other anonymous route, skips it.
func TestAccountRateLimit_ManyPeopleFromOneAddressMeetNoAddressLimit(t *testing.T) {
	t.Parallel()
	h := accountChain(t, slowLimit(5), slowLimit(1))
	const office = "198.51.100.1"
	for i := range 200 {
		if got := passed(t, h, office, loginBody("rep"+strconv.Itoa(i)+"@example.com"), 1); got != 1 {
			t.Fatalf("rep %d behind the office address was refused", i)
		}
	}
	if got := passedOn(t, h, "/other", office, `{}`, 6); got != 5 {
		t.Fatalf("another anonymous route from the office: %d of 6 passed, want the global limiter's 5", got)
	}
}

// A route its handler limits per person (refresh, reset-password: a token names the
// person) meets no address limit either.
func TestPublicChain_PersonLimitedRoutesSkipTheGlobalAddressLimiter(t *testing.T) {
	t.Parallel()
	h := accountChain(t, slowLimit(2), slowLimit(1))
	if got := passedOn(t, h, "/refresh", "198.51.100.1", `{"refresh_token":"x"}`, 50); got != 50 {
		t.Fatalf("refresh from one address: %d of 50 passed the chain", got)
	}
}

// The limit never asks whether an account exists, and treats what does not parse as an
// address like what does: every input has its own bucket with the same budget, so
// neither a 429 nor its timing tells an unknown account, or an invalid address, from a
// known one. Spellings of one address are one person.
func TestAccountRateLimit_EveryInputIsCountedAlike(t *testing.T) {
	t.Parallel()
	h := accountChain(t, slowLimit(1000), slowLimit(2))
	for _, typed := range []string{"nobody-ever@example.com", "not-an-address", "", "a b@c"} {
		if got := passed(t, h, "198.51.100.1", loginBody(typed), 2); got != 2 {
			t.Errorf("%q: %d of 2 passed", typed, got)
		}
		if !refusal(t, h, "198.51.100.1", loginBody(typed)) {
			t.Errorf("%q: the third try was not refused", typed)
		}
	}
	got := passed(t, h, "198.51.100.3", loginBody("carol@example.com"), 1) + passed(t, h, "198.51.100.4", loginBody(" Carol@Example.COM"), 1)
	if got != 2 {
		t.Fatalf("two spellings of carol: %d of 2 passed", got)
	}
	if !refusal(t, h, "198.51.100.5", loginBody("CAROL@example.com")) {
		t.Fatal("a third spelling of one address has its own bucket")
	}
}

// A body the route cannot parse names no account: no limiter counts it, and the handler
// still reads it (and refuses it, at no cost) exactly as it would have.
func TestAccountRateLimit_AMalformedBodyReachesTheHandlerUnchanged(t *testing.T) {
	t.Parallel()
	for _, body := range []string{`not json`, `{"email":5}`, `[1,2]`, `{"email":"alice@example.com"`} {
		t.Run(body, func(t *testing.T) {
			t.Parallel()
			h := accountChain(t, slowLimit(2), slowLimit(1))
			for i := 1; i <= 5; i++ {
				w := signInAs(t.Context(), h, "198.51.100.1", body)
				if w.Code != http.StatusOK || w.Body.String() != body {
					t.Fatalf("request %d = %d %q, want the handler to read the body unchanged", i, w.Code, w.Body.String())
				}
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

// The person map is bounded like every limiter's. When it is full, a new person is not
// refused (made-up emails holding it full would otherwise refuse every new sign-in):
// the request is passed on, and the account lockout still counts it. Tracked people
// keep their buckets.
func TestAccountRateLimit_AFullMapPassesNewPeopleAndKeepsTrackedOnes(t *testing.T) {
	t.Parallel()
	person := slowLimit(1)
	person.MaxKeys = 1
	h := accountChain(t, slowLimit(1000), person)
	if got := passed(t, h, "198.51.100.1", loginBody("alice@example.com"), 1); got != 1 {
		t.Fatal("alice's first try was refused")
	}
	if !refusal(t, h, "198.51.100.2", loginBody("alice@example.com")) {
		t.Fatal("alice's tracked bucket at the cap did not refuse her second try")
	}
	if got := passed(t, h, "198.51.100.1", loginBody("bob@example.com"), 3); got != 3 {
		t.Fatalf("bob, untracked at the cap: %d of 3 passed, want all (the lockout counts them)", got)
	}
}

func TestPublicChain_RefusesAnInconsistentPersonLimit(t *testing.T) {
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
			c.AccountRateLimits = httpmw.AccountRateLimits{signIn: slowLimit(2)}
		},
		"a keyer without limits": func(c *httpmw.PublicChainConfig) {
			c.AccountKeyer = keyer
		},
		"an account route with an address limit": func(c *httpmw.PublicChainConfig) {
			c.AccountRateLimits = httpmw.AccountRateLimits{signIn: slowLimit(2)}
			c.AccountKeyer = keyer
			c.RouteRateLimits = httpmw.RouteRateLimits{signIn: slowLimit(5)}
		},
		"a person-limited route with an address limit": func(c *httpmw.PublicChainConfig) {
			c.PersonLimitedRoutes = []string{tokenRoute}
			c.RouteRateLimits = httpmw.RouteRateLimits{tokenRoute: slowLimit(5)}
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
