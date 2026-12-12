package bulkimport

import (
	"errors"
	"strconv"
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
