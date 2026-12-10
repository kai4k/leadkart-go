package bulkimport

import (
	"errors"
	"math"
	"net/http"
	"slices"
	"strconv"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
)

// ErrRefused matches a [*RefusedError] with errors.Is.
var ErrRefused = errors.New("bulk import: chunk refused")

// ErrConflict is a commit the company changed under (a unique violation after the verdicts
// passed): nothing was written; a fresh dry run names the rows.
var ErrConflict = errors.New("bulk import: the company changed under the commit")

// ErrCommandIDRequired is a commit sent without X-Command-Id. Only a command id lets a retried
// commit replay its stored answer (rather than be judged again, every row then already there) and
// lets a retried refusal name the same chunk ([RefusalChunkID]), so the import log counts it once.
// A dry run needs none.
var ErrCommandIDRequired = errors.New("bulk import: a commit requires X-Command-Id")

// ErrRetryWithoutImport is a retry from the Import inbox that names no import: a retry lands under the
// import that held its row (its claims, the records' source reference and its log line all name it).
var ErrRetryWithoutImport = errors.New("bulk import: a retry names the import that held its row")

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

// AnswerOversized is the idempotency middleware's oversize answer (idempotency.OversizeAnswer,
// wired in cmd/api): a POST on one of [Paths] whose body is over the limit is 413
// [ErrCodeTooLarge], the answer [Decode] gives without X-Command-Id; any other request writes
// nothing and answers false (the middleware's generic 413).
func AnswerOversized(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPost || !slices.Contains(Paths(), r.URL.Path) {
		return false
	}
	writeTooLarge(w)
	return true
}

func writeTooLarge(w http.ResponseWriter) {
	httpanswer.WriteProblem(w, http.StatusRequestEntityTooLarge, ErrCodeTooLarge, "the chunk is over the body limit; send fewer rows")
}

// WriteError answers the bulk refusals and reports whether err was one of them: a
// [*RefusedError] is 422 [ErrCodeChunkRefused] with the results, a [*RateLimitedError] 429
// [ErrCodeRateLimited] with Retry-After in whole seconds rounded up (at least 1),
// [ErrConflict] 409 [ErrCodeConflict], an [*http.MaxBytesError] 413 [ErrCodeTooLarge],
// [ErrCommandIDRequired] 400 [ErrCodeCommandIDRequired] naming the header.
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
	case errors.Is(err, ErrCommandIDRequired):
		httpanswer.WriteFieldProblem(w, http.StatusBadRequest, ErrCodeCommandIDRequired,
			"a commit needs an X-Command-Id; send the same one when retrying the chunk", map[string][]string{CommandIDField: {CodeRequired}})
	case errors.Is(err, ErrConflict):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeConflict, "the company changed while the chunk was imported; check the file again")
	case errors.As(err, &tooLarge):
		writeTooLarge(w)
	default:
		return false
	}
	return true
}
