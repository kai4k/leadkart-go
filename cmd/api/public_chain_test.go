package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/idempotency"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// These tests drive the chain through buildPublicChain, the constructor main()
// itself calls, so each wiring mistake that used to survive (a dropped option, two
// routes' limits swapped, the route limiter moved behind idempotency) fails here.

type chainVerifier map[string]*jwt.Claims

func (v chainVerifier) Verify(token string) (*jwt.Claims, error) {
	if c, ok := v[token]; ok {
		return c, nil
	}
	return nil, errors.New("bad token")
}

func chainClaims(tenant, person string) *jwt.Claims {
	c := &jwt.Claims{TenantID: tenant, MembershipID: person + "-m"}
	c.Subject = person
	return c
}

// distinctBursts gives every credential route its own burst and a refill so slow
// it never matters inside a test, so the number of requests a route admits is
// exactly its configured burst.
//
// The route that names an account (Login) is limited per person; every request below
// that carries the same body is one person. Refresh is limited per session by its
// handler, so the chain does not count it at all.
func distinctBursts() config.RateLimitConfig {
	slow := func(burst int) config.RouteLimit { return config.RouteLimit{PerMinute: 0.0001, Burst: burst} }
	return config.RateLimitConfig{
		Login:              slow(2),
		Refresh:            slow(3),
		TenantRegistration: slow(7),
		SharedDocument:     slow(11),
		CaptchaChallenge:   slow(13),
	}
}

// chainConfig is the production configuration with a server secret, which the
// sign-in limit's account key derives from.
func chainConfig(trusted string) config.AppConfig {
	cfg := config.Defaults()
	cfg.HTTP.TrustedProxies = trusted
	cfg.JWT = config.JWTConfig{KeyID: "test-k1", SigningKey: "0123456789abcdef0123456789abcdef"}
	return cfg
}

type builtChain struct {
	handler http.Handler
	runs    *atomic.Int32
}

func newChain(t *testing.T, trusted string, v chainVerifier) builtChain {
	t.Helper()
	cfg := chainConfig(trusted)
	cfg.RateLimit = distinctBursts()
	return newChainFrom(t, cfg, v)
}

func newChainFrom(t *testing.T, cfg config.AppConfig, v chainVerifier) builtChain {
	t.Helper()
	mw, err := buildPublicChain(cfg, silentLogger(), idempotency.NewInMemoryStore(time.Now), v, time.Now, nil)
	if err != nil {
		t.Fatalf("buildPublicChain: %v", err)
	}
	runs := &atomic.Int32{}
	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		runs.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	})
	return builtChain{handler: mw(inner), runs: runs}
}

func (c builtChain) do(t *testing.T, method, path, remote, xff, bearer, commandID string) *httptest.ResponseRecorder {
	t.Helper()
	return c.send(t, method, path, remote, xff, bearer, commandID, `{"n":1}`)
}

func (c builtChain) send(t *testing.T, method, path, remote, xff, bearer, commandID, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	r.RemoteAddr = remote
	if xff != "" {
		r.Header.Set("X-Forwarded-For", xff)
	}
	if bearer != "" {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	if commandID != "" {
		r.Header.Set(idempotency.CommandIDHeader, commandID)
	}
	w := httptest.NewRecorder()
	c.handler.ServeHTTP(w, r)
	return w
}

// A per-address route admits exactly its configured burst per client, and the first
// refusal is 429 with Retry-After. A swapped pair of routes, a dropped RouteRateLimits
// option or a changed per-route number changes the count.
func TestPublicChain_EachAddressLimitedRouteAdmitsExactlyItsOwnBurst(t *testing.T) {
	t.Parallel()
	want := map[string]struct {
		method string
		burst  int
	}{
		"/api/v1/tenants":               {http.MethodPost, 7},
		"/api/v1/auth/login/challenges": {http.MethodGet, 13},
	}
	for path, route := range want {
		method, burst := route.method, route.burst
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			c := newChain(t, "none", nil)
			for i := 1; i <= burst; i++ {
				if w := c.do(t, method, path, "203.0.113.5:4000", "", "", ""); w.Code != http.StatusOK {
					t.Fatalf("request %d of %d = %d, want 200", i, burst, w.Code)
				}
			}
			w := c.do(t, method, path, "203.0.113.5:4000", "", "", "")
			if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
				t.Fatalf("request %d = %d (Retry-After %q), want 429 with Retry-After", burst+1, w.Code, w.Header().Get("Retry-After"))
			}
			// Another client is unaffected: the bucket is per client.
			if w := c.do(t, method, path, "203.0.113.6:4000", "", "", ""); w.Code != http.StatusOK {
				t.Fatalf("another client = %d, want 200", w.Code)
			}
		})
	}
}

// Owner decision 2026-11-29: no per-address limit counts the credential routes, the
// global anonymous one included. Under the production limits, 200 people behind one
// office address each sign in, and 200 refreshes pass the chain (the handler limits
// them per session).
func TestPublicChain_TheCredentialRoutesMeetNoAddressLimit(t *testing.T) {
	t.Parallel()
	c := newChainFrom(t, chainConfig("none"), nil)
	const office = "203.0.113.5:4000"
	for i := range 200 {
		rep := loginAs("rep" + strconv.Itoa(i) + "@example.com")
		if w := c.send(t, http.MethodPost, "/api/v1/auth/login", office, "", "", "", rep); w.Code != http.StatusOK {
			t.Fatalf("rep %d signing in = %d, want it through to the handler", i, w.Code)
		}
		if w := c.do(t, http.MethodPost, "/api/v1/auth/refresh", office, "", "", ""); w.Code != http.StatusOK {
			t.Fatalf("refresh %d = %d, want it through to the handler", i, w.Code)
		}
	}
	// The global anonymous limiter still holds every other anonymous route.
	refused := false
	for range 200 {
		if w := c.do(t, http.MethodGet, "/api/v1/anything-else", office, "", "", ""); w.Code == http.StatusTooManyRequests {
			refused = true
			break
		}
	}
	if !refused {
		t.Fatal("the global per-address limiter no longer holds the other anonymous routes")
	}
}

// Behind a trusted BFF, two users are two buckets (the forwarded client), and a
// user cannot reach another's bucket by writing a hop to the left.
func TestPublicChain_TheTrustedProxyListIsWired(t *testing.T) {
	t.Parallel()
	const route = "/api/v1/tenants" // per address, burst 7
	const burst = 7
	c := newChain(t, "10.0.0.0/8", nil)
	for i := range burst {
		if w := c.do(t, http.MethodPost, route, "10.0.0.5:4000", "198.51.100.1", "", ""); w.Code != http.StatusOK {
			t.Fatalf("user A request %d = %d", i+1, w.Code)
		}
	}
	if w := c.do(t, http.MethodPost, route, "10.0.0.5:4000", "198.51.100.1", "", ""); w.Code != http.StatusTooManyRequests {
		t.Fatalf("user A over the burst = %d, want 429", w.Code)
	}
	if w := c.do(t, http.MethodPost, route, "10.0.0.5:4000", "198.51.100.2", "", ""); w.Code != http.StatusOK {
		t.Fatalf("user B behind the same BFF = %d, want 200 (own bucket)", w.Code)
	}
	// A hop the client wrote itself, left of the one the BFF appended, moves nothing.
	if w := c.do(t, http.MethodPost, route, "10.0.0.5:4000", "garbage, 198.51.100.1", "", ""); w.Code != http.StatusTooManyRequests {
		t.Fatalf("user A with junk written to the left = %d, want 429 (still A's bucket)", w.Code)
	}
	// An untrusted peer's header is not believed.
	for i := range burst {
		if w := c.do(t, http.MethodPost, route, "203.0.113.9:4000", "198.51.100.77", "", ""); w.Code != http.StatusOK {
			t.Fatalf("untrusted peer request %d = %d", i+1, w.Code)
		}
	}
	if w := c.do(t, http.MethodPost, route, "203.0.113.9:4000", "198.51.100.78", "", ""); w.Code != http.StatusTooManyRequests {
		t.Fatalf("untrusted peer rotating its header = %d, want 429 (keyed by its socket address)", w.Code)
	}
}

// A BFF that forgets the header puts everyone in the peer's bucket: the chain
// still answers (it must not fail open), and the limiter keys the peer.
func TestPublicChain_ATrustedPeerWithoutAHeaderIsKeyedByThePeer(t *testing.T) {
	t.Parallel()
	c := newChain(t, "10.0.0.0/8", nil)
	for range 7 {
		c.do(t, http.MethodPost, "/api/v1/tenants", "10.0.0.5:4000", "", "", "")
	}
	if w := c.do(t, http.MethodPost, "/api/v1/tenants", "10.0.0.5:4000", "", "", ""); w.Code != http.StatusTooManyRequests {
		t.Fatalf("= %d, want 429 on the shared peer bucket", w.Code)
	}
}

// The route limiter sits BEFORE idempotency: a request the limiter refuses is
// never answered from a stored response. With the order reversed, replays of a
// stored 2xx would be served past the limit.
func TestPublicChain_TheRouteLimiterRunsBeforeIdempotency(t *testing.T) {
	t.Parallel()
	v := chainVerifier{"a": chainClaims("tenant-a", "person-a")}
	c := newChain(t, "none", v)
	key := uuid.NewString()
	const path = "/api/v1/tenants" // burst 7
	var codes []int
	for range 9 {
		codes = append(codes, c.do(t, http.MethodPost, path, "203.0.113.5:4000", "", "a", key).Code)
	}
	for i, code := range codes {
		want := http.StatusOK
		if i >= 7 {
			want = http.StatusTooManyRequests
		}
		if code != want {
			t.Fatalf("request %d = %d, want %d (all: %v)", i+1, code, want, codes)
		}
	}
	if got := c.runs.Load(); got != 1 {
		t.Fatalf("handler ran %d times, want 1 (the first execution; the rest are replays or refusals)", got)
	}
}

// The idempotency scope is the verified caller: two tenants using the same key,
// body and path each execute. With the default (anonymous, per client) keyer the
// second would be handed the first's response.
func TestPublicChain_TheIdempotencyScopeIsTheVerifiedCaller(t *testing.T) {
	t.Parallel()
	v := chainVerifier{
		"a": chainClaims("tenant-a", "person-a"),
		"b": chainClaims("tenant-b", "person-b"),
	}
	c := newChain(t, "none", v)
	key := uuid.NewString()
	for _, bearer := range []string{"a", "b"} {
		w := c.do(t, http.MethodPost, "/api/v1/leads", "203.0.113.5:4000", "", bearer, key)
		if w.Code != http.StatusOK || w.Header().Get(idempotency.ReplayHeader) != "" {
			t.Fatalf("caller %s = %d replay=%q, want a fresh execution", bearer, w.Code, w.Header().Get(idempotency.ReplayHeader))
		}
	}
	if got := c.runs.Load(); got != 2 {
		t.Fatalf("handler ran %d times, want 2", got)
	}
	if w := c.do(t, http.MethodPost, "/api/v1/leads", "203.0.113.5:4000", "", "a", key); w.Header().Get(idempotency.ReplayHeader) != "true" {
		t.Fatalf("the same caller repeating the key must replay, got %d", w.Code)
	}
}

func loginAs(addr string) string {
	return `{"email":` + strconv.Quote(addr) + `,"password":"Wrong-Password-1!"}`
}

// Owner decision 2026-11-29: sign-in is limited per person, from every address
// together. Colleagues behind one office address each have their own bucket; one
// person's tries from many addresses share one.
func TestPublicChain_AccountRoutesCountEachPersonFromEveryAddress(t *testing.T) {
	t.Parallel()
	for path, burst := range map[string]int{"/api/v1/auth/login": 2} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			c := newChain(t, "10.0.0.0/8", nil)
			const office = "198.51.100.1"
			for i := 1; i <= burst; i++ {
				from := "198.51.100." + strconv.Itoa(10+i) // a new address each try
				if w := c.send(t, http.MethodPost, path, "10.0.0.5:4000", from, "", "", loginAs("alice@example.com")); w.Code != http.StatusOK {
					t.Fatalf("alice try %d = %d, want 200", i, w.Code)
				}
			}
			if w := c.send(t, http.MethodPost, path, "10.0.0.5:4000", office, "", "", loginAs("Alice@Example.com")); w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
				t.Fatalf("alice over her burst from yet another address = %d, want 429 with Retry-After", w.Code)
			}
			if w := c.send(t, http.MethodPost, path, "10.0.0.5:4000", office, "", "", loginAs("bob@example.com")); w.Code != http.StatusOK {
				t.Fatalf("bob behind the same office address = %d, want 200 (own bucket)", w.Code)
			}
		})
	}
}

// Under the production limits one person's wrong passwords meet the lockout before the
// limiter: MaxFailedLogins + 2 tries pass the chain, for a known and an unknown account
// alike, from any mix of addresses, before the first 429.
func TestPublicChain_TheProductionSignInLimitLetsAPersonReachTheLockout(t *testing.T) {
	t.Parallel()
	c := newChainFrom(t, chainConfig("none"), nil)
	if config.Defaults().RateLimit.Login.Burst != person.MaxFailedLogins+2 {
		t.Fatalf("Login burst %d, want MaxFailedLogins + 2 = %d", config.Defaults().RateLimit.Login.Burst, person.MaxFailedLogins+2)
	}
	for _, addr := range []string{"known@example.com", "nobody-ever@example.com"} {
		for i := 1; i <= person.MaxFailedLogins+2; i++ {
			from := "203.0.113." + strconv.Itoa(i) + ":4000"
			if w := c.send(t, http.MethodPost, "/api/v1/auth/login", from, "", "", "", loginAs(addr)); w.Code != http.StatusOK {
				t.Fatalf("%s try %d = %d, want it through to the handler", addr, i, w.Code)
			}
		}
		if w := c.send(t, http.MethodPost, "/api/v1/auth/login", "203.0.113.99:4000", "", "", "", loginAs(addr)); w.Code != http.StatusTooManyRequests {
			t.Fatalf("%s try %d = %d, want 429", addr, person.MaxFailedLogins+3, w.Code)
		}
	}
}

// The person limit's account key derives from the server secret; with none the chain
// does not build (no unkeyed or plain email key is ever used instead).
func TestBuildPublicChain_RefusesToKeyAccountsWithoutAServerSecret(t *testing.T) {
	t.Parallel()
	cfg := config.Defaults()
	cfg.HTTP.TrustedProxies = "none"
	if _, err := buildPublicChain(cfg, silentLogger(), idempotency.NewInMemoryStore(time.Now), chainVerifier{}, time.Now, nil); err == nil {
		t.Fatal("want an error")
	}
}

func TestBuildPublicChain_RefusesAnUnparseableTrustedProxyList(t *testing.T) {
	t.Parallel()
	cfg := config.Defaults()
	cfg.HTTP.TrustedProxies = "not-an-ip"
	if _, err := buildPublicChain(cfg, silentLogger(), idempotency.NewInMemoryStore(time.Now), chainVerifier{}, time.Now, nil); err == nil {
		t.Fatal("want an error")
	}
}

// Owner decision 5 (2026-12-08): normal signed-in use never meets a 429. A member's general bucket
// holds at least 200 calls at once (a Team page load is a dozen; "Activate all" walks several
// pages) and refills at least 50 a second, while an anonymous address keeps the tight bucket.
func TestPublicChain_AMemberNeverMeetsTheAnonymousLimit(t *testing.T) {
	t.Parallel()
	if apiMemberRateBurst < 200 || apiMemberRatePerSecond < 50 {
		t.Fatalf("member bucket %v/s burst %d, want at least 50/s burst 200", apiMemberRatePerSecond, apiMemberRateBurst)
	}
	v := chainVerifier{"a": chainClaims("tenant-a", "person-a")}
	c := newChainFrom(t, chainConfig("none"), v)
	for i := range 200 {
		if code := c.do(t, http.MethodGet, "/api/v1/users", "203.0.113.9:4000", "", "a", "").Code; code != http.StatusOK {
			t.Fatalf("signed-in call %d of 200 at once: %d, want 200", i+1, code)
		}
	}
	anonymous := 0
	// Twice the burst: the bucket refills while the loop runs, and a loaded machine must not hide the refusal.
	for range 2 * apiIPRateBurst {
		if c.do(t, http.MethodGet, "/api/v1/users", "203.0.113.10:4000", "", "", "").Code == http.StatusTooManyRequests {
			anonymous++
		}
	}
	if anonymous == 0 {
		t.Fatalf("an anonymous address past its burst of %d was never refused", apiIPRateBurst)
	}
}
