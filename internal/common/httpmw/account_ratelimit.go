package httpmw

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/leadkart/leadkart-go/internal/common/email"
)

// AccountKeyer names the account a credential request is about, as an opaque key that
// is never the account name itself. "" means the request names none the route can read
// (a malformed body, which the handler refuses before any work): no limit then applies.
type AccountKeyer func(r *http.Request) string

// AccountRateLimits maps exact "METHOD /path" keys to the per-person bucket of a
// credential route whose body names an account (sign-in, password-reset request). The
// route is limited per person only, from every address together (owner decision
// 2026-11-29, ADR 0068 D11 addendum 2): no per-address limiter counts it, so an office
// or a mobile carrier's shared address (CGNAT) signs in any number of people, and one
// account from any number of sources meets one limit sized to reach the account
// lockout. Password spraying (one password over many accounts) is therefore bounded by
// no address limit; the compensating control is the breached-password block at every
// password set.
type AccountRateLimits map[string]LimiterConfig

// JSONEmailAccount is the [AccountKeyer] of a route whose JSON body names the account in
// its "email" field (POST /auth/login, POST /auth/request-password-reset). The key is
// the hex of [email.Pseudonymizer.OfInput]: the stand-in of the address's canonical form
// (the one the handler signs in with) when the input parses, otherwise of the trimmed,
// lowercased input. Spellings of one address are one person, and the limit treats unknown accounts,
// known accounts and non-addresses alike and its 429 reveals none of them. The body is
// read through the chain's cap and put back, so the handler reads exactly the bytes the
// client sent; a body that is not a JSON object with a string "email" (one the handler
// refuses as malformed) names no account.
func JSONEmailAccount(p email.Pseudonymizer) AccountKeyer {
	return func(r *http.Request) string {
		body, ok := peekBody(r, DefaultMaxBodyBytes)
		if !ok {
			return ""
		}
		var named struct {
			Email string `json:"email"`
		}
		// A Decoder reads the first JSON value exactly as the handlers do (trailing
		// bytes ignored, field names matched the same way), so the account read here is
		// the one the handler acts on.
		if err := json.NewDecoder(bytes.NewReader(body)).Decode(&named); err != nil {
			return ""
		}
		return hex.EncodeToString(p.OfInput(named.Email))
	}
}

// replayBody is a request body that yields the bytes already read, then the rest.
type replayBody struct {
	io.Reader
	io.Closer
}

// peekBody reads at most limit bytes of the body and puts them back in front of
// whatever was not read, so the next reader sees the body unchanged (and, past the
// chain's [BodyLimit], the same error). ok is false when the body is longer than limit
// or a read failed.
func peekBody(r *http.Request, limit int64) ([]byte, bool) {
	if r.Body == nil || r.Body == http.NoBody {
		return nil, true
	}
	buf, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	r.Body = replayBody{Reader: io.MultiReader(bytes.NewReader(buf), r.Body), Closer: r.Body}
	if err != nil || int64(len(buf)) > limit {
		return nil, false
	}
	return buf, true
}

// accountRateLimit applies the per-person buckets, keyed by the account alone; a request
// that names no account is passed on (the handler refuses it before any work).
//
// Unlike the other limiters, a full map does not refuse a new person. At the cap the map
// first drops every bucket back at its burst, and a login bucket used once is back at its
// burst after 10 s, so holding the map full takes about 50,000 made-up emails below
// their burst at once, about 5,000 sign-in attempts a second. Failing closed would then
// refuse every new sign-in platform wide; failing open drops only this tier, which the
// account lockout (per canonical account, phantom rows included) already undercuts. A
// new person at the cap is passed on to the handler and still counted by the lockout and
// bounded by the Argon2 gate.
//
// Failing open is silent by nature (no 429 shows it), so every such request increments
// the OpenTelemetry counter leadkart.http.account_limit_capped (attributes: the route's
// method and path) and a WARN names the route at most once a minute
// ([accountCapWarnEvery]). Neither carries the email or its stand-in.
func accountRateLimit(routes AccountRateLimits, account AccountKeyer, log *slog.Logger, meter metric.Meter, now func() time.Time) Middleware {
	limiters := make(map[string]*KeyedLimiter, len(routes))
	for route, cfg := range routes {
		limiters[route] = newKeyedLimiter(cfg, now)
	}
	capped := newCapSignal(log, meter, now)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			l, ok := limiters[r.Method+" "+r.URL.Path]
			if !ok {
				next.ServeHTTP(w, r)
				return
			}
			a := account(r)
			if a == "" {
				next.ServeHTTP(w, r)
				return
			}
			allowed, wait, full := l.allowAt(LimiterKey(a), l.now())
			if full {
				capped(r)
			} else if !allowed {
				writeRateLimited(w, retryAfterSeconds(wait))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// accountCapWarnEvery spaces the WARN of a full person map: one line a minute names the
// route; the counter carries the volume.
const accountCapWarnEvery = time.Minute

// newCapSignal returns the counter-and-WARN reporter of a request let through because
// its person map is full.
func newCapSignal(log *slog.Logger, meter metric.Meter, now func() time.Time) func(r *http.Request) {
	counter, err := meter.Int64Counter("leadkart.http.account_limit_capped",
		metric.WithDescription("Requests on a per-person limited route passed on unmetered by that tier because its key map was full (fail open)."))
	var lastWarn atomic.Int64
	return func(r *http.Request) {
		if err == nil {
			counter.Add(r.Context(), 1, metric.WithAttributes(
				attribute.String("http.request.method", r.Method),
				attribute.String("http.route", r.URL.Path),
			))
		}
		t := now().UnixNano()
		prev := lastWarn.Load()
		if t-prev >= int64(accountCapWarnEvery) && lastWarn.CompareAndSwap(prev, t) {
			log.WarnContext(r.Context(), "per-person rate-limit map is full: new people pass on to the account lockout unmetered by this tier; a key-flooding attack may be under way",
				"method", r.Method, "route", r.URL.Path)
		}
	}
}
