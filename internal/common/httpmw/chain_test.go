package httpmw_test

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/httpmw"
	"github.com/leadkart/leadkart-go/internal/common/idempotency"
)

func publicChainFor(t *testing.T, trustedCSV string, routes httpmw.RouteRateLimits) http.Handler {
	t.Helper()
	trusted, err := httpmw.ParseTrustedProxies(trustedCSV)
	if err != nil {
		t.Fatal(err)
	}
	chain := httpmw.PublicChain(httpmw.PublicChainConfig{
		Logger:           slog.New(slog.NewTextHandler(io.Discard, nil)),
		IdempotencyStore: idempotency.NewInMemoryStore(time.Now),
		Now:              time.Now,
		IPRateLimit:      httpmw.LimiterConfig{RatePerSecond: 0.001, Burst: 3},
		TrustedProxies:   trusted,
		RouteRateLimits:  routes,
	})
	return chain(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) }))
}

// Behind the BFF every request has the BFF as socket peer; the global bucket
// must follow the forwarded client, not the proxy.
func TestPublicChain_GlobalLimiterFollowsForwardedClientFromTrustedPeer(t *testing.T) {
	t.Parallel()
	h := publicChainFor(t, "127.0.0.1", nil)
	for range 3 {
		do(t.Context(), h, "GET", "/x", "127.0.0.1:9", "198.51.100.1")
	}
	if rec := do(t.Context(), h, "GET", "/x", "127.0.0.1:9", "198.51.100.1"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("exhausted client: %d, want 429", rec.Code)
	}
	if rec := do(t.Context(), h, "GET", "/x", "127.0.0.1:9", "198.51.100.2"); rec.Code == http.StatusTooManyRequests {
		t.Fatal("a second client behind the same proxy shares the first one's bucket")
	}
}

func TestPublicChain_NoTrustedProxiesIgnoresForwardedFor(t *testing.T) {
	t.Parallel()
	h := publicChainFor(t, "", nil)
	for i := range 3 {
		do(t.Context(), h, "GET", "/x", "203.0.113.9:9", "198.51.100."+string(rune('1'+i)))
	}
	if rec := do(t.Context(), h, "GET", "/x", "203.0.113.9:9", "198.51.100.77"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("rotating X-Forwarded-For escaped the limit: %d", rec.Code)
	}
}

func TestPublicChain_RouteLimitIsTighterThanTheGlobalOne(t *testing.T) {
	t.Parallel()
	h := publicChainFor(t, "127.0.0.1", httpmw.RouteRateLimits{"POST /login": {RatePerSecond: 0.001, Burst: 1}})
	if rec := do(t.Context(), h, "POST", "/login", "127.0.0.1:9", "198.51.100.1"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("first: %d, want the handler's 401", rec.Code)
	}
	if rec := do(t.Context(), h, "POST", "/login", "127.0.0.1:9", "198.51.100.1"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("second: %d, want 429 from the route limit", rec.Code)
	}
}

// Fix round 12, item 3(c): one IPv6 /48 is 65 536 /64s, each with its own full
// bucket. The credential routes therefore also count by /48 at four times the per-/64
// rate, so a site that rotates /64s hits a ceiling; IPv4 is untouched.
func TestPublicChain_RouteLimitsAlsoCountPerIPv6Block(t *testing.T) {
	t.Parallel()
	routes := httpmw.RouteRateLimits{"POST /login": {RatePerSecond: 0.001, Burst: 2}} // 2 per /64, 8 per /48
	h := publicChainFor(t, "127.0.0.1", routes)
	const peer = "127.0.0.1:9"

	// Many distinct /64s of ONE /48: each is far below its own limit, the /48 is not.
	allowed := 0
	for i := range 30 {
		xff := "2001:db8:1:" + strconv.FormatInt(int64(i)+1, 16) + "::1"
		if rec := do(t.Context(), h, "POST", "/login", peer, xff); rec.Code != http.StatusTooManyRequests {
			allowed++
		}
	}
	if allowed != 2*httpmw.IPv6BlockRateMultiplier {
		t.Fatalf("a /48 got %d requests through across its /64s, want exactly %d (4x the per-/64 burst of 2)", allowed, 2*httpmw.IPv6BlockRateMultiplier)
	}
	// A different /48 is a different bucket.
	if rec := do(t.Context(), h, "POST", "/login", peer, "2001:db8:2:1::1"); rec.Code == http.StatusTooManyRequests {
		t.Fatalf("another /48 was limited: %d", rec.Code)
	}
	// IPv4 is limited by its own bucket only (burst 2), not by any block.
	for i := range 2 {
		if rec := do(t.Context(), h, "POST", "/login", peer, "198.51.100."+strconv.Itoa(10+i)); rec.Code == http.StatusTooManyRequests {
			t.Fatalf("distinct IPv4 clients share a bucket: %d", rec.Code)
		}
	}
	for range 2 {
		do(t.Context(), h, "POST", "/login", peer, "198.51.100.77")
	}
	if rec := do(t.Context(), h, "POST", "/login", peer, "198.51.100.77"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("an IPv4 client's own bucket did not limit: %d", rec.Code)
	}
}

// Review G4 M-6: the member bucket must not remove every per-address ceiling. One address that
// holds many member tokens still hits a generous outer bucket (SignedInAddressMultiplier times the
// address rate), and it counts signed-in traffic only, so anonymous callers keep their own bucket.
func TestPublicChain_SignedInTrafficStillHasAnOuterAddressCeiling(t *testing.T) {
	t.Parallel()
	trusted, err := httpmw.ParseTrustedProxies("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	h := httpmw.PublicChain(httpmw.PublicChainConfig{
		Logger:           slog.New(slog.NewTextHandler(io.Discard, nil)),
		IdempotencyStore: idempotency.NewInMemoryStore(time.Now),
		Now:              time.Now,
		IPRateLimit:      httpmw.LimiterConfig{RatePerSecond: 0.001, Burst: 3},
		MemberRateLimit:  httpmw.LimiterConfig{RatePerSecond: 0.001, Burst: 3},
		TrustedProxies:   trusted,
		MemberKey:        func(r *http.Request) string { return r.Header.Get("X-Test-Member") },
	})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	as := func(member, client string) int {
		r := httptest.NewRequestWithContext(t.Context(), "GET", "/x", nil)
		r.RemoteAddr = "127.0.0.1:9"
		r.Header.Set("X-Forwarded-For", client)
		if member != "" {
			r.Header.Set("X-Test-Member", member)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec.Code
	}
	ceiling := 3 * httpmw.SignedInAddressMultiplier
	for i := range ceiling {
		if code := as("flood-"+strconv.Itoa(i), "203.0.113.7"); code != http.StatusOK {
			t.Fatalf("request %d of %d from one address with its own member: %d, want 200", i+1, ceiling, code)
		}
	}
	if code := as("flood-new", "203.0.113.7"); code != http.StatusTooManyRequests {
		t.Errorf("one address past the signed-in ceiling with a fresh member: %d, want 429", code)
	}
	if code := as("", "203.0.113.7"); code != http.StatusOK {
		t.Errorf("an anonymous request from that address: %d, want 200 (the ceiling counts signed-in traffic only)", code)
	}
	if code := as("flood-new", "203.0.113.8"); code != http.StatusOK {
		t.Errorf("another address: %d, want 200", code)
	}
}

// Final review N-7(b): a whole office behind one NAT address must not share the general bucket
// once signed in. The global limiter keys a signed-in request by the member (what MemberKey
// names from the verified token), and keeps the client address for everyone else. Owner decision 5
// (2026-12-08): a member's bucket is its own size (MemberRateLimit, 5 here), larger than an
// anonymous address's (IPRateLimit, 3 here), so normal signed-in use never meets a 429.
func TestPublicChain_GlobalLimiterKeysSignedInTrafficByMember(t *testing.T) {
	t.Parallel()
	trusted, err := httpmw.ParseTrustedProxies("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	memberOf := func(r *http.Request) string { return r.Header.Get("X-Test-Member") }
	h := httpmw.PublicChain(httpmw.PublicChainConfig{
		Logger:           slog.New(slog.NewTextHandler(io.Discard, nil)),
		IdempotencyStore: idempotency.NewInMemoryStore(time.Now),
		Now:              time.Now,
		IPRateLimit:      httpmw.LimiterConfig{RatePerSecond: 0.001, Burst: 3},
		MemberRateLimit:  httpmw.LimiterConfig{RatePerSecond: 0.001, Burst: 5},
		TrustedProxies:   trusted,
		MemberKey:        memberOf,
	})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	as := func(member, client string) int {
		r := httptest.NewRequestWithContext(t.Context(), "GET", "/x", nil)
		r.RemoteAddr = "127.0.0.1:9"
		r.Header.Set("X-Forwarded-For", client)
		if member != "" {
			r.Header.Set("X-Test-Member", member)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec.Code
	}
	// ten members behind ONE address each get their own bucket, of the member size
	for i := range 10 {
		for range 5 {
			if code := as("member-"+strconv.Itoa(i), "198.51.100.1"); code != http.StatusOK {
				t.Fatalf("member %d behind a shared address: %d, want 200 (own bucket)", i, code)
			}
		}
	}
	// one member is one bucket wherever they come from
	for range 5 {
		as("member-x", "198.51.100.2")
	}
	if code := as("member-x", "198.51.100.3"); code != http.StatusTooManyRequests {
		t.Errorf("the same member from another address: %d, want 429 (one bucket per member)", code)
	}
	// anonymous traffic is still keyed by the client address
	for range 3 {
		as("", "198.51.100.9")
	}
	if code := as("", "198.51.100.9"); code != http.StatusTooManyRequests {
		t.Errorf("anonymous client past its burst: %d, want 429", code)
	}
	// a member bucket and an address bucket are different keys: the member's use does not drain the address's
	if code := as("", "198.51.100.1"); code != http.StatusOK {
		t.Errorf("an anonymous request from the office address: %d, want 200 (its own address bucket)", code)
	}
}

// A chain that keys by member needs the member bucket's size: no silent fallback to the address's.
func TestPublicChain_MemberKeyNeedsAMemberRateLimit(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("PublicChain with MemberKey and no MemberRateLimit did not panic")
		}
	}()
	httpmw.PublicChain(httpmw.PublicChainConfig{
		Logger:           slog.New(slog.NewTextHandler(io.Discard, nil)),
		IdempotencyStore: idempotency.NewInMemoryStore(time.Now),
		Now:              time.Now,
		IPRateLimit:      httpmw.LimiterConfig{RatePerSecond: 1, Burst: 3},
		MemberKey:        func(*http.Request) string { return "m" },
	})
}

// The refusal of an unreadable query is part of the public chain, so every
// route has it (the handler behind the chain answers 401 here; a refused query
// never reaches it), and a flood of such queries is still counted by the limiter.
func TestPublicChain_RefusesAnUnreadableQueryAndStillCountsIt(t *testing.T) {
	t.Parallel()
	h := publicChainFor(t, "127.0.0.1", nil) // global burst 3
	for i := range 3 {
		rec := do(t.Context(), h, "GET", "/x?q=%00", "127.0.0.1:9", "198.51.100.5")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("request %d with a NUL in the query: %d, want 400 from the chain", i, rec.Code)
		}
	}
	if rec := do(t.Context(), h, "GET", "/x?q=%ff", "127.0.0.1:9", "198.51.100.5"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("bad queries were not counted by the limiter: %d, want 429", rec.Code)
	}
	if rec := do(t.Context(), h, "GET", "/x?q=ram", "127.0.0.1:9", "198.51.100.6"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("a readable query: %d, want the handler's 401", rec.Code)
	}
}

// Review AUD I-2: RefusalAudit sees every answer the chain gives before the handler (a limiter's 429,
// an unreadable query's 400) as well as the handler's own: it wraps the limiters and idempotency.
func TestPublicChain_RefusalAuditWrapsTheLimiters(t *testing.T) {
	t.Parallel()
	var seen []int
	audit := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rec := httptest.NewRecorder()
			next.ServeHTTP(rec, r)
			seen = append(seen, rec.Code)
			w.WriteHeader(rec.Code)
		})
	}
	h := httpmw.PublicChain(httpmw.PublicChainConfig{
		Logger:           slog.New(slog.NewTextHandler(io.Discard, nil)),
		IdempotencyStore: idempotency.NewInMemoryStore(time.Now),
		Now:              time.Now,
		IPRateLimit:      httpmw.LimiterConfig{RatePerSecond: 0.001, Burst: 1},
		RefusalAudit:     audit,
	})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusCreated) }))
	do(t.Context(), h, "POST", "/x", "203.0.113.9:9", "")
	do(t.Context(), h, "POST", "/x", "203.0.113.9:9", "")
	if len(seen) != 2 || seen[0] != http.StatusCreated || seen[1] != http.StatusTooManyRequests {
		t.Fatalf("refusal audit saw %v, want [201 429]", seen)
	}
}

// The canonical order, outer to inner: Correlation, request log, Recover, rate limit, idempotency. A panic
// is therefore logged as a 500 under its correlation id, and a limited request never reaches idempotency.
func TestPublicChain_Order(t *testing.T) {
	t.Parallel()
	var log bytes.Buffer
	keyed := 0
	h := httpmw.PublicChain(httpmw.PublicChainConfig{
		Logger:           slog.New(slog.NewJSONHandler(&log, nil)),
		IdempotencyStore: idempotency.NewInMemoryStore(time.Now),
		Now:              time.Now,
		IPRateLimit:      httpmw.LimiterConfig{RatePerSecond: 0.001, Burst: 1},
		IdempotencyKeyer: func(*http.Request) string { keyed++; return idempotency.Ineligible },
	})(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("planted") }))
	send := func() *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(t.Context(), "POST", "/x", nil)
		r.Header.Set("X-Command-Id", "0199f1a0-0000-7000-8000-000000000001")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}

	first := send()
	id := first.Header().Get("X-Correlation-ID")
	if first.Code != http.StatusInternalServerError || id == "" {
		t.Fatalf("a panic answered %d with correlation id %q, want 500 and an id", first.Code, id)
	}
	ended := false
	for line := range strings.Lines(log.String()) {
		ended = ended || strings.Contains(line, `"status":500`) && strings.Contains(line, id)
	}
	if !ended {
		t.Fatalf("no request log line records the 500 under %s:\n%s", id, log.String())
	}

	keyed = 0
	limited := send()
	if limited.Code != http.StatusTooManyRequests || limited.Header().Get("X-Correlation-ID") == "" {
		t.Fatalf("over the limit: %d, correlation id %q; want 429 with an id", limited.Code, limited.Header().Get("X-Correlation-ID"))
	}
	if keyed != 0 {
		t.Fatal("a rate-limited request reached idempotency")
	}
}
