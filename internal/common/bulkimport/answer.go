package bulkimport

import (
	"errors"
	"math"
	"net/http"
	"strconv"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
)

// ErrRefused matches a [*RefusedError] with errors.Is.
var ErrRefused = errors.New("bulk import: chunk refused")

// ErrConflict is a commit the company changed under (a unique violation after the verdicts
// passed): nothing was written; a fresh dry run names the rows.
var ErrConflict = errors.New("bulk import: the company changed under the commit")

// RefusedError is a commit with at least one failing row: nothing was written, and Results is
// the verdict of every row of the chunk.
type RefusedError struct {
	Results []RowResult
}

func (e *RefusedError) Error() string {
	return "bulk import: chunk refused, " + strconv.Itoa(countFailed(e.Results)) + " rows failed"
}

// Is makes errors.Is(err, ErrRefused) match.
func (e *RefusedError) Is(target error) bool { return target == ErrRefused }

func countFailed(results []RowResult) int {
	n := 0
	for _, r := range results {
		if !r.OK {
			n++
		}
	}
	return n
}

// answer is the 200 body of a chunk.
type answer struct {
	Results []RowResult `json:"results"`
}

// refusal is the 422 body of a refused chunk: the problem and the per-row results.
type refusal struct {
	httpanswer.Problem
	Results []RowResult `json:"results"`
}

// messageRefused is the human text of a refused chunk.
const messageRefused = "one or more rows are refused and nothing was imported; see results"

// WriteResults answers 200 with the verdict of every row: a dry run, or a committed chunk.
func WriteResults(w http.ResponseWriter, results []RowResult) {
	if results == nil {
		results = []RowResult{}
	}
	httpanswer.WriteJSON(w, http.StatusOK, answer{Results: results})
}

// WriteError answers the bulk refusals and reports whether err was one of them: a
// [*RefusedError] is 422 [ErrCodeChunkRefused] with the results, a [*RateLimitedError] 429
// [ErrCodeRateLimited] with Retry-After in whole seconds rounded up (at least 1),
// [ErrConflict] 409 [ErrCodeConflict], an [*http.MaxBytesError] 413 [ErrCodeTooLarge].
// Anything else writes nothing and is the caller's to map.
func WriteError(w http.ResponseWriter, err error) bool {
	var (
		refused  *RefusedError
		limited  *RateLimitedError
		tooLarge *http.MaxBytesError
	)
	switch {
	case err == nil:
		return false
	case errors.As(err, &refused):
		httpanswer.WriteJSON(w, http.StatusUnprocessableEntity, refusal{
			Problem: httpanswer.NewProblem(http.StatusUnprocessableEntity, ErrCodeChunkRefused, messageRefused),
			Results: refused.Results,
		})
	case errors.As(err, &limited):
		w.Header().Set("Retry-After", strconv.Itoa(max(1, int(math.Ceil(limited.RetryAfter.Seconds())))))
		httpanswer.WriteProblem(w, http.StatusTooManyRequests, ErrCodeRateLimited, "the company's import budget is spent; try again after Retry-After seconds")
	case errors.Is(err, ErrConflict):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeConflict, "the company changed while the chunk was imported; check the file again")
	case errors.As(err, &tooLarge):
		httpanswer.WriteProblem(w, http.StatusRequestEntityTooLarge, ErrCodeTooLarge, "the chunk is over the body limit; send fewer rows")
	default:
		return false
	}
	return true
}
