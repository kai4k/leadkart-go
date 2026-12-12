package bulkimporthttp

import (
	"errors"
	"math"
	"net/http"
	"strconv"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
)

// answer is the 200 body of a chunk.
type answer struct {
	Results []bulkimport.RowResult `json:"results"`
}

// refusal is the 422 body of a refused chunk: the problem and the per-row results.
type refusal struct {
	httpanswer.Problem
	Results []bulkimport.RowResult `json:"results"`
}

// messageRefused is the human text of a refused chunk.
const messageRefused = "one or more rows are refused and nothing was imported; see results"

// WriteResults answers 200 with the verdict of every row: a dry run, or a committed chunk.
func WriteResults(w http.ResponseWriter, results []bulkimport.RowResult) {
	if results == nil {
		results = []bulkimport.RowResult{}
	}
	httpanswer.WriteJSON(w, http.StatusOK, answer{Results: results})
}

func writeTooLarge(w http.ResponseWriter) {
	httpanswer.WriteProblem(w, http.StatusRequestEntityTooLarge, bulkimport.ErrCodeTooLarge, "the chunk is over the body limit; send fewer rows")
}

// WriteError answers the bulk refusals and reports whether err was one of them: a
// [*bulkimport.RefusedError] is 422 [bulkimport.ErrCodeChunkRefused] with the results, a
// [*RateLimitedError] 429 [bulkimport.ErrCodeRateLimited] with Retry-After in whole seconds rounded
// up (at least 1), [bulkimport.ErrConflict] 409 [bulkimport.ErrCodeConflict], an
// [*http.MaxBytesError] 413 [bulkimport.ErrCodeTooLarge], [bulkimport.ErrCommandIDRequired] 400
// [bulkimport.ErrCodeCommandIDRequired] naming the header. Anything else writes nothing and is the
// caller's to map.
func WriteError(w http.ResponseWriter, err error) bool {
	var (
		refused  *bulkimport.RefusedError
		limited  *RateLimitedError
		tooLarge *http.MaxBytesError
	)
	switch {
	case err == nil:
		return false
	case errors.As(err, &refused):
		httpanswer.WriteJSON(w, http.StatusUnprocessableEntity, refusal{
			Problem: httpanswer.NewProblem(http.StatusUnprocessableEntity, bulkimport.ErrCodeChunkRefused, messageRefused),
			Results: refused.Results,
		})
	case errors.As(err, &limited):
		w.Header().Set("Retry-After", strconv.Itoa(max(1, int(math.Ceil(limited.RetryAfter.Seconds())))))
		httpanswer.WriteProblem(w, http.StatusTooManyRequests, bulkimport.ErrCodeRateLimited, "the company's import budget is spent; try again after Retry-After seconds")
	case errors.Is(err, bulkimport.ErrCommandIDRequired):
		httpanswer.WriteFieldProblem(w, http.StatusBadRequest, bulkimport.ErrCodeCommandIDRequired,
			"a commit needs an X-Command-Id; send the same one when retrying the chunk", map[string][]string{bulkimport.CommandIDField: {bulkimport.CodeRequired}})
	case errors.Is(err, bulkimport.ErrConflict):
		httpanswer.WriteProblem(w, http.StatusConflict, bulkimport.ErrCodeConflict, "the company changed while the chunk was imported; check the file again")
	case errors.As(err, &tooLarge):
		writeTooLarge(w)
	default:
		return false
	}
	return true
}

// landedAnswer is the 200 body of a per-row chunk.
type landedAnswer struct {
	ImportID uuid.UUID           `json:"import_id"`
	Results  []bulkimport.Landed `json:"results"`
}

// WriteLanded answers 200 {"import_id", "results": [Landed...]}: a dry run, or a committed chunk.
func WriteLanded(w http.ResponseWriter, res bulkimport.LandingResult) {
	rows := res.Rows
	if rows == nil {
		rows = []bulkimport.Landed{}
	}
	httpanswer.WriteJSON(w, http.StatusOK, landedAnswer{ImportID: res.ImportID, Results: rows})
}
