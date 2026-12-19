package httpmw

import (
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/idempotency"
)

// RouteRateLimits maps "METHOD /path" route patterns to tighter buckets.
type RouteRateLimits map[string]LimiterConfig

// RouteRateLimit applies a per-route, per-client token bucket on top of the
// global limiter for credential and abuse-prone anonymous endpoints (login,
// refresh, password reset, email-change confirm, tenant registration).
//
// A key is a ServeMux pattern and is matched as the mux matches it, so a near-miss path is a 404, not
// a way around the limit, and a route with a wildcard has one bucket per client whatever it names.
// Each route has its own buckets, keyed by keyer (the forwarded client, see [ClientIPKeyer]).
func RouteRateLimit(routes RouteRateLimits, keyer LimiterKeyer) Middleware {
	return routeRateLimit(routes, keyer, time.Now)
}

func routeRateLimit(routes RouteRateLimits, keyer LimiterKeyer, now func() time.Time) Middleware {
	if keyer == nil {
		panic("httpmw: RouteRateLimit keyer required")
	}
	limiters := make(map[string]*RateLimiter, len(routes))
	for route, cfg := range routes {
		limiters[route] = newRateLimiter(cfg, keyer, now)
	}
	matcher := idempotency.NewRouteMatcher(slices.Collect(maps.Keys(routes)))
	return func(next http.Handler) http.Handler {
		wrapped := make(map[string]http.Handler, len(limiters))
		for route, l := range limiters {
			wrapped[route] = l.Middleware()(next)
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if h, ok := wrapped[matcher.Pattern(r)]; ok {
				h.ServeHTTP(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
