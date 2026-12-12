// Package bulkimporthttp is the HTTP side of the bulk import contract (design 2026-12-12 §4.9): the
// strict chunk decoders, the 200 / 422 / 409 / 413 / 429 answers, the per-row kinds' route and retry handlers,
// the request's command id and the per-company budget. It is a ports-only helper: only a module's
// ports and cmd import it. The published language (kinds, row outcomes, chunk facts) stays in
// [bulkimport].
package bulkimporthttp

import "github.com/leadkart/leadkart-go/internal/common/bulkimport"

// Route is one kind's bulk import route (POST): each module's ports declare theirs (BulkRoutes), and
// cmd/api composes them into the idempotency middleware's oversize answer ([AnswerOversized]).
type Route struct {
	Kind bulkimport.Kind
	Path string
}

// Paths is the paths of routes, in their order, a fresh slice.
func Paths(routes []Route) []string {
	out := make([]string, 0, len(routes))
	for _, r := range routes {
		out = append(out, r.Path)
	}
	return out
}
