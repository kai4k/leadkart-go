package httpanswer

import (
	"errors"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
)

// ErrCodeInvalidCursor is the machine code of a cursor this list did not issue for the sort it is
// replayed against (another sort, a cursor from before cursor v2, a tampered one): the web restarts
// the list from its first page (ADR 00NN).
const ErrCodeInvalidCursor = "invalid_cursor"

// messageInvalidCursor is the human text of [ErrCodeInvalidCursor].
const messageInvalidCursor = "this page cursor is not one this list issued for this sort; start again from the first page"

// ListQueryProblem answers a list query the shared grammar refused (ADR 00NN): a *listquery.Error is
// 400 with its own code and detail, a pagination.ErrInvalidCursor is 400 invalid_cursor; each answers
// true. Anything else writes nothing and answers false: the caller's to answer (a 500), a
// pagination.ErrCursorTooLong (the server minting a cursor over the cap), a
// listquery.ErrSpecNotRegistered (a list parsed through a spec that is not the registered one) and a
// listquery.ErrUndeclaredFilter (a parser asked for a key its spec does not declare) included.
func ListQueryProblem(w http.ResponseWriter, err error) bool {
	var le *listquery.Error
	switch {
	case errors.As(err, &le):
		WriteProblem(w, http.StatusBadRequest, le.Code, le.Detail)
	case errors.Is(err, pagination.ErrInvalidCursor):
		WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidCursor, messageInvalidCursor)
	default:
		return false
	}
	return true
}
