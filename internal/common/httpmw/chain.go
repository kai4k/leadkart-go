package httpmw

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"time"

	"go.opentelemetry.io/otel"

	"github.com/leadkart/leadkart-go/internal/common/idempotency"
)

// Middleware is the canonical http.Handler-shaped middleware
// signature used throughout the codebase. Aliased here so the chain
// composer doesn't repeat the long form everywhere.
type Middleware = func(http.Handler) http.Handler

// Chain composes a list of middleware into a single function applied
// outer-first → inner-last. Equivalent to nesting the calls by hand
// but easier to read + reorder.
//
// Example:
//
//	handler := httpmw.Chain(
//	    httpmw.Correlation(),
//	    httpmw.RequestLog(log, trusted),
//	    httpmw.Recover(log),
//	)(mux)
//
// is equivalent to:
//
//	handler := httpmw.Correlation()(httpmw.RequestLog(log, trusted)(httpmw.Recover(log)(mux)))
//
// The first arg is the OUTERMOST layer; the last arg is the layer
// closest to the inner handler.
func Chain(mws ...Middleware) Middleware {
	return func(next http.Handler) http.Handler {
		// Apply right-to-left so the FIRST mw in the slice ends up
		// OUTERMOST in the resulting wrapper.
		h := next
		for i := len(mws) - 1; i >= 0; i-- {
			h = mws[i](h)
		}
		return h
	}
}

// PublicChainConfig configures the canonical public-API middleware
// chain. All required fields panic if zero.
type PublicChainConfig struct {
	// Logger is the destination for request logs + recover panic logs.
	// Required.
	Logger *slog.Logger

	// IdempotencyStore backs the X-Command-Id replay protection. Pass
	// idempotency.NewStore(pool) in production. Required.
	IdempotencyStore idempotency.Store

	// IdempotencyTTL is the per-record retention. Zero falls back to
	// idempotency.DefaultTTL (24h, Stripe canon).
	IdempotencyTTL time.Duration

	// Now is the clock. Pass time.Now in production; tests inject a
	// deterministic clock. Required.
	Now func() time.Time

	// IPRateLimit configures the per-IP token bucket for anonymous +
	// pre-auth traffic. Zero values panic — rate limiting is required
	// per security.md.
	IPRateLimit LimiterConfig

	// MemberRateLimit is the bucket of each signed-in member ([PublicChainConfig.MemberKey]),
	// required with MemberKey. It is sized so normal use never meets a 429 (owner decision 5,
	// 2026-12-08: a page load fans out to a dozen calls, a bulk flow to many pages): the
	// anonymous address bucket stays the tight one.
	MemberRateLimit LimiterConfig

	// IdempotencyKeyer scopes X-Command-Id records per caller (and may mark a
	// request [idempotency.Ineligible]). Nil means idempotency is off: the header
	// is ignored. cmd/api passes authn.IdempotencyCallerKeyer, whose scope is the
	// verified tenant + person + membership + session + tenant scope + route.
	IdempotencyKeyer idempotency.CallerKeyer
	// IdempotencyOversize, when set, writes the 413 of a request with X-Command-Id whose body is
	// over the limit, for the routes it answers for (cmd/api: the bulk import routes answer
	// import_chunk_too_large); nil, or a false answer, is the generic 413. Either way the route
	// never runs.
	IdempotencyOversize idempotency.OversizeAnswer

	// ReplayFields names the routes whose 2xx body carries a secret: of their answer the
	// idempotency store keeps only these fields ([idempotency.WithReplayFields]).
	ReplayFields map[string][]string

	// RouteBodyLimits raises the request-body cap of the named "METHOD /path" routes above
	// [DefaultMaxBodyBytes] (an upload); it holds for the body limit and for idempotency, which
	// hashes the body. Every other route keeps the default.
	RouteBodyLimits map[string]int64

	// RequiredCommandID names the "METHOD /path" routes that move money or stock
	// ([idempotency.WithRequiredCommandID]).
	RequiredCommandID []string

	// CommandScope is whose command ids those of RequiredCommandID are; required with it.
	CommandScope idempotency.CommandScoper

	// LimiterNow is the clock of the limiters' sweeps and refills. Nil means
	// time.Now; tests inject a fixed or stepped clock.
	LimiterNow func() time.Time

	// TrustedProxies are the reverse proxies (the web BFF, an ingress) whose
	// X-Forwarded-For is believed; see [ClientIP]. Empty = trust nobody: every
	// client is keyed by its socket address.
	TrustedProxies []netip.Prefix

	// RouteRateLimits are the tighter per-route buckets for credential and
	// abuse-prone anonymous routes, applied after the global IP limiter. Empty =
	// none.
	RouteRateLimits RouteRateLimits

	// AccountRateLimits are the per-person buckets of the credential routes whose body
	// names an account; AccountKeyer reads the account. Set both or neither. Empty =
	// none. An account route is limited per person only: no per-address limiter counts
	// it (the global one skips it, and it may have no RouteRateLimits entry).
	AccountRateLimits AccountRateLimits
	AccountKeyer      AccountKeyer

	// PersonLimitedRoutes are further exact "METHOD /path" routes whose handler limits
	// them per person (POST /auth/refresh per session, named by the token the request
	// carries). Like the account routes, no
	// per-address limiter counts them, and they may have no RouteRateLimits entry.
	PersonLimitedRoutes []string

	// MemberKey names the signed-in member behind a request ("" when anonymous or the
	// token does not verify). When it returns one, the GLOBAL limiter keys the request by
	// that member instead of the client address, so an office behind one NAT address does not
	// share a bucket once signed in (final review N-7(b)). The per-route limiters stay keyed
	// by client address: they guard credential and anonymous routes. Nil keys everything by
	// client address.
	MemberKey func(r *http.Request) string

	// RefusalAudit, when set, wraps the limiters, the query check and idempotency (inside the
	// correlation, the request log, Recover, the body limit and the client address): it sees every
	// answer the chain gives before the handler. cmd/api passes authn.AuditRefusalsBeforeRouting, which
	// records a verified caller's refused write (review AUD I-2, ADR 0087 decision 5). Nil = none.
	RefusalAudit Middleware
}

// SignedInAddressMultiplier is how many members' worth of the member rate one client address may
// spend on signed-in requests, over all the members behind it (review G4 M-6). The member bucket
// is the everyday limit; this is the ceiling that keeps one address with many tokens finite.
const SignedInAddressMultiplier = 10

func (c PublicChainConfig) limiterClock() func() time.Time {
	if c.LimiterNow != nil {
		return c.LimiterNow
	}
	return time.Now
}

// PublicChain returns the canonical middleware chain for the public
// HTTP API host. Order (outer → inner):
//
//	Correlation       — mint/echo X-Correlation-ID
//	SecurityHeaders   — OWASP Secure Headers floor on every response
//	RequestLog        — start/end structured log line
//	Recover           — catch panics → 500
//	BodyLimit         — 1 MiB request-body cap (OWASP API4)
//	RefusalAudit      — audits a verified caller's write refused below (when configured)
//	IPRateLimit       — per-client-IP token bucket (trusted-proxy aware); skips the
//	                    person-limited routes
//	RouteRateLimit    — tighter per-route, per-client buckets (when configured)
//	AccountRateLimit  — per-person buckets of the routes that name an account
//	RefuseUnreadableQuery — 400 for a query string holding U+0000 or non-UTF-8 bytes
//	Idempotency       — X-Command-Id replay protection
//	(per-route auth + handler — wired by ports.AddRoutes)
//
// SecurityHeaders sits OUTSIDE Recover so panic-derived 500s also carry
// the OWASP floor (X-Content-Type-Options, X-Frame-Options, HSTS,
// Referrer-Policy).
//
// otelhttp wraps THIS chain — see cmd/api/main.go. Putting otelhttp
// outside makes the OTel span cover the entire request lifecycle
// including rate-limit decisions; putting it inside misses 429s.
func PublicChain(cfg PublicChainConfig) Middleware {
	personRoutes := cfg.mustBeValid()

	keyer := ClientIPKeyer(cfg.TrustedProxies)
	addressKeyer, anonymousKeyer, memberKeyer := globalKeyers(cfg, keyer, personRoutes)
	ipLimiter := newRateLimiter(cfg.IPRateLimit, anonymousKeyer, cfg.limiterClock())
	var memberLimiter *RateLimiter
	if memberKeyer != nil {
		memberLimiter = newRateLimiter(cfg.MemberRateLimit, memberKeyer, cfg.limiterClock())
	}
	addrCeiling := signedInAddressCeiling(cfg, addressKeyer)

	idemKeyer := cfg.IdempotencyKeyer
	if idemKeyer == nil {
		// No scope policy, no idempotency: X-Command-Id is ignored. A scope is a
		// security decision (who may replay whose answer), so there is no default
		// that guesses one; cmd/api passes authn.IdempotencyCallerKeyer.
		idemKeyer = func(*http.Request) string { return idempotency.Ineligible }
	}

	mws := []Middleware{
		Correlation(),
		SecurityHeaders(),
		RequestLog(cfg.Logger, cfg.TrustedProxies),
		Recover(cfg.Logger),
		BodyLimit(DefaultMaxBodyBytes, cfg.RouteBodyLimits),
		ClientAddress(cfg.Logger, cfg.TrustedProxies),
		nameMember(cfg.MemberKey),
	}
	if cfg.RefusalAudit != nil {
		mws = append(mws, cfg.RefusalAudit)
	}
	mws = append(mws, ipLimiter.Middleware())
	if memberLimiter != nil {
		mws = append(mws, memberLimiter.Middleware())
	}
	if addrCeiling != nil {
		mws = append(mws, addrCeiling.Middleware())
	}
	if len(cfg.RouteRateLimits) > 0 {
		mws = append(mws, routeRateLimit(cfg.RouteRateLimits, keyer, cfg.limiterClock()))
		// A second, coarser bucket per route for IPv6 clients, keyed by /48 at
		// IPv6BlockRateMultiplier times the per-/64 rate: without it one /48 is 65 536
		// /64s, each with its own full bucket. IPv4 has no block key and is unaffected.
		mws = append(mws, routeRateLimit(scaledRouteLimits(cfg.RouteRateLimits, IPv6BlockRateMultiplier), ClientBlockKeyer(cfg.TrustedProxies), cfg.limiterClock()))
	}
	if len(cfg.AccountRateLimits) > 0 {
		mws = append(mws, accountRateLimit(cfg.AccountRateLimits, cfg.AccountKeyer, cfg.Logger, otel.Meter("leadkart/httpmw"), cfg.limiterClock()))
	}
	// After the rate limiters (a flood of bad queries is still counted), before
	// anything that reads the query.
	mws = append(mws, RefuseUnreadableQuery())
	mws = append(mws, idempotency.MiddlewareWithOversize(cfg.IdempotencyStore, cfg.Now, cfg.IdempotencyTTL, idemKeyer, cfg.Logger, cfg.IdempotencyOversize,
		idempotency.WithRouteBodyLimits(cfg.RouteBodyLimits), idempotency.WithReplayFields(cfg.ReplayFields),
		idempotency.WithRequiredCommandID(cfg.RequiredCommandID, cfg.CommandScope)))
	return Chain(mws...)
}

// mustBeValid panics on a configuration the chain cannot run safely with, and answers the
// person-limited routes.
func (c PublicChainConfig) mustBeValid() map[string]struct{} {
	if c.Logger == nil {
		panic("httpmw: PublicChain Logger required")
	}
	if c.IdempotencyStore == nil {
		panic("httpmw: PublicChain IdempotencyStore required")
	}
	if c.Now == nil {
		panic("httpmw: PublicChain Now required")
	}
	if c.IPRateLimit.RatePerSecond <= 0 || c.IPRateLimit.Burst <= 0 {
		panic("httpmw: PublicChain IPRateLimit must set RatePerSecond and Burst")
	}
	if c.MemberKey != nil && (c.MemberRateLimit.RatePerSecond <= 0 || c.MemberRateLimit.Burst <= 0) {
		panic("httpmw: PublicChain MemberKey needs MemberRateLimit's RatePerSecond and Burst")
	}
	if (len(c.AccountRateLimits) > 0) != (c.AccountKeyer != nil) {
		panic("httpmw: PublicChain AccountRateLimits and AccountKeyer go together")
	}
	personRoutes := personLimitedRoutes(c)
	for route := range personRoutes {
		// Owner decision 2026-11-29: the credential routes are limited per person, never
		// per network address.
		if _, ok := c.RouteRateLimits[route]; ok {
			panic(fmt.Errorf("httpmw: PublicChain person-limited route %s may have no per-address limit in RouteRateLimits", route))
		}
	}
	return personRoutes
}

// signedInAddressCeiling is the second, generous bucket per client address that counts signed-in
// requests only (review G4 M-6): the member bucket alone would remove every per-address ceiling for
// signed-in traffic, since one address holding N member tokens gets N buckets. Anonymous requests
// have no member key, so the keyer returns "" and the limiter skips them: their address bucket is
// the general one. nil when the chain keys nothing by member.
func signedInAddressCeiling(cfg PublicChainConfig, keyer LimiterKeyer) *RateLimiter {
	if cfg.MemberKey == nil {
		return nil
	}
	ceiling := cfg.MemberRateLimit
	ceiling.RatePerSecond *= SignedInAddressMultiplier
	ceiling.Burst *= SignedInAddressMultiplier
	return newRateLimiter(ceiling, func(r *http.Request) LimiterKey {
		if memberOf(r) == "" {
			return ""
		}
		return keyer(r)
	}, cfg.limiterClock())
}

// globalKeyers returns the keyer of the signed-in address ceiling (the client address), of the
// anonymous limiter (the client address of a request that names no member) and of the member
// limiter (the signed-in member, nil when [PublicChainConfig.MemberKey] is nil: then the address
// keys everything). All skip the person-limited routes ("" = not limited): those meet no
// per-address bucket.
func globalKeyers(cfg PublicChainConfig, keyer LimiterKeyer, personRoutes map[string]struct{}) (address, anonymous, member LimiterKeyer) {
	address = func(r *http.Request) LimiterKey {
		if _, ok := personRoutes[r.Method+" "+r.URL.Path]; ok {
			return ""
		}
		return keyer(r)
	}
	if cfg.MemberKey == nil {
		return address, address, nil
	}
	anonymous = func(r *http.Request) LimiterKey {
		if memberOf(r) != "" {
			return ""
		}
		return address(r)
	}
	member = func(r *http.Request) LimiterKey {
		if address(r) == "" {
			return ""
		}
		if m := memberOf(r); m != "" {
			return LimiterKey("member:" + m)
		}
		return ""
	}
	return address, anonymous, member
}

type memberCtxKey struct{}

// nameMember resolves the signed-in member once per request ([PublicChainConfig.MemberKey]: a
// token verification) for the three limiters that read it; nil names nobody.
func nameMember(key func(*http.Request) string) Middleware {
	return func(next http.Handler) http.Handler {
		if key == nil {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if m := key(r); m != "" {
				r = r.WithContext(context.WithValue(r.Context(), memberCtxKey{}, m))
			}
			next.ServeHTTP(w, r)
		})
	}
}

// memberOf is the member [nameMember] resolved, "" when anonymous.
func memberOf(r *http.Request) string {
	m, _ := r.Context().Value(memberCtxKey{}).(string)
	return m
}

// personLimitedRoutes is the set of routes no per-address limiter counts: the account
// routes and [PublicChainConfig.PersonLimitedRoutes].
func personLimitedRoutes(cfg PublicChainConfig) map[string]struct{} {
	out := make(map[string]struct{}, len(cfg.AccountRateLimits)+len(cfg.PersonLimitedRoutes))
	for route := range cfg.AccountRateLimits {
		out[route] = struct{}{}
	}
	for _, route := range cfg.PersonLimitedRoutes {
		out[route] = struct{}{}
	}
	return out
}

// scaledRouteLimits returns routes with every bucket's rate and burst multiplied by
// factor.
func scaledRouteLimits(routes RouteRateLimits, factor int) RouteRateLimits {
	out := make(RouteRateLimits, len(routes))
	for route, c := range routes {
		c.RatePerSecond *= float64(factor)
		c.Burst *= factor
		out[route] = c
	}
	return out
}
