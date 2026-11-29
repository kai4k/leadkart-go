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
// (a malformed body): the pair limit then does not apply and the route's per-client
// ceiling alone counts the request.
type AccountKeyer func(r *http.Request) string

// AccountRateLimits maps exact "METHOD /path" keys to the per-(client, account) bucket
// of a credential route whose body names an account (sign-in, password-reset request).
// The same route's [RouteRateLimits] entry is then its per-client ceiling over every
// account together. This is the Auth0 / Okta brute-force shape: an office or a mobile
// carrier's shared address (CGNAT) is not one bucket for everyone behind it, one
// account from one source still meets a limit sized to reach the account lockout, and
// many accounts from one source (credential stuffing) meet the ceiling.
type AccountRateLimits map[string]LimiterConfig

// JSONEmailAccount is the [AccountKeyer] of a route whose JSON body names the account in
// its "email" field (POST /auth/login, POST /auth/request-password-reset). The key is
// the hex of [email.Pseudonymizer.OfInput]: the stand-in of the address's canonical form
// (the one the handler signs in with) when the input parses, otherwise of the trimmed,
// lowercased input. Spellings of one address are one pair, and the pair limit treats unknown accounts,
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

// accountRateLimit applies the per-(client, account) buckets. The pair key is the
// client key and the account key together; a request with neither is passed on (the
// ceiling has already counted it).
//
// Unlike the other limiters, a full pair map does not refuse a new pair. At the cap the
// map first drops every bucket back at its burst, and a login pair used once is back at
// its burst after 10 s, so holding the map full takes about 50,000 pairs below their
// burst at once: at the login ceiling (5/s) about 50 per IPv4 address, so about 1,000
// IPv4 addresses, or about 250 IPv6 /48s (200 each at the /48 bucket's 20/s); the reset
// request needs far more. Failing closed would then refuse every new sign-in platform
// wide; failing open drops only the pair tier, which the account lockout already
// undercuts. A new pair at the cap is passed on to the handler, still counted by the
// per-client ceiling, the /48 block bucket and the account lockout.
//
// Failing open is silent by nature (no 429 shows it), so every such request increments
// the OpenTelemetry counter leadkart.http.account_limit_capped (attributes: the route's
// method and path) and a WARN names the route at most once a minute
// ([accountCapWarnEvery]). Neither carries the email or its stand-in.
func accountRateLimit(routes AccountRateLimits, client LimiterKeyer, account AccountKeyer, log *slog.Logger, meter metric.Meter, now func() time.Time) Middleware {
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
			c := client(r)
			if c == "" {
				next.ServeHTTP(w, r)
				return
			}
			a := account(r)
			if a == "" {
				next.ServeHTTP(w, r)
				return
			}
			allowed, wait, full := l.allowAt(LimiterKey(string(c)+" "+a), l.now())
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

// accountCapWarnEvery spaces the WARN of a full pair map: one line a minute names the
// route; the counter carries the volume.
const accountCapWarnEvery = time.Minute

// newCapSignal returns the counter-and-WARN reporter of a request let through because
// its pair map is full.
func newCapSignal(log *slog.Logger, meter metric.Meter, now func() time.Time) func(r *http.Request) {
	counter, err := meter.Int64Counter("leadkart.http.account_limit_capped",
		metric.WithDescription("Requests on a per-(client, account) limited route passed on unmetered by that tier because its key map was full (fail open)."))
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
			log.WarnContext(r.Context(), "per-account rate-limit map is full: new (client, account) pairs pass on to the per-client ceiling and the account lockout; a key-flooding attack may be under way",
				"method", r.Method, "route", r.URL.Path)
		}
	}
}
