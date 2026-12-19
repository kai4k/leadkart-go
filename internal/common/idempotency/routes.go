package idempotency

import (
	"net/http"
	"net/url"
	"strings"
)

// RouteMatcher tells which of a fixed set of route patterns a request is for, so a middleware can
// name a route that has wildcards.
type RouteMatcher struct{ routes []route }

type route struct {
	pattern, method string
	segments        []string
}

// NewRouteMatcher takes patterns of the form "METHOD /a/{name}/b" and panics on any other.
func NewRouteMatcher(patterns []string) RouteMatcher {
	routes := make([]route, 0, len(patterns))
	for _, p := range patterns {
		method, path, ok := strings.Cut(p, " ")
		if !ok || !strings.HasPrefix(path, "/") {
			panic("idempotency: route pattern must be \"METHOD /path\": " + p)
		}
		routes = append(routes, route{pattern: p, method: method, segments: strings.Split(path, "/")})
	}
	return RouteMatcher{routes: routes}
}

// Pattern answers the pattern r is for, or "" when none is. As in [http.ServeMux], a GET pattern
// also takes HEAD, segments are compared unescaped and a literal segment beats a wildcard.
func (m RouteMatcher) Pattern(r *http.Request) string {
	segments := strings.Split(r.URL.EscapedPath(), "/")
	for i, s := range segments {
		if plain, err := url.PathUnescape(s); err == nil {
			segments[i] = plain
		}
	}
	best, bestLiterals := "", -1
	for _, rt := range m.routes {
		if rt.method != r.Method && (rt.method != http.MethodGet || r.Method != http.MethodHead) {
			continue
		}
		if literals, ok := rt.match(segments); ok && literals > bestLiterals {
			best, bestLiterals = rt.pattern, literals
		}
	}
	return best
}

// match reports how many of the route's literal segments the request's segments matched.
func (rt route) match(segments []string) (literals int, ok bool) {
	if len(segments) != len(rt.segments) {
		return 0, false
	}
	for i, want := range rt.segments {
		switch {
		case strings.HasPrefix(want, "{") && segments[i] != "":
		case want == segments[i]:
			literals++
		default:
			return 0, false
		}
	}
	return literals, true
}
