package bulkimporthttp

import (
	"net/http"
	"slices"
)

// AnswerOversized is the idempotency middleware's oversize answer (idempotency.OversizeAnswer, wired
// in cmd/api over the bulk routes every module's ports declare): a POST on one of paths whose body is
// over the limit is 413 [bulkimport.ErrCodeTooLarge], the answer [Decode] gives without X-Command-Id;
// any other request writes nothing and answers false (the middleware's generic 413). It keeps its own
// copy of paths.
func AnswerOversized(paths []string) func(w http.ResponseWriter, r *http.Request) bool {
	paths = slices.Clone(paths)
	return func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPost || !slices.Contains(paths, r.URL.Path) {
			return false
		}
		writeTooLarge(w)
		return true
	}
}
