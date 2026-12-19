// Package routematch tells which of a set of route patterns a request is for, with the meaning
// [http.ServeMux] gives them, so a middleware can name a route that has wildcards.
package routematch

import "net/http"

// Matcher matches requests against a fixed set of patterns.
type Matcher struct{ mux *http.ServeMux }

// New builds a matcher over ServeMux patterns such as "GET /api/v1/things/{id}"; it panics on a
// pattern ServeMux would refuse.
func New(patterns []string) Matcher {
	mux := http.NewServeMux()
	for _, p := range patterns {
		mux.Handle(p, http.NotFoundHandler())
	}
	return Matcher{mux: mux}
}

// Pattern answers the pattern r is for, or "" when none is.
func (m Matcher) Pattern(r *http.Request) string {
	_, pattern := m.mux.Handler(r)
	return pattern
}
