package completenesshttp

import (
	"errors"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
)

// ErrCodeFieldAlreadySet is a fill of a field the record already has (fill-only); errors names
// each such request member.
const ErrCodeFieldAlreadySet = "field_already_set"

// WriteAlreadySet answers 422 field_already_set when err is (or wraps) a
// [*completeness.AlreadySetError], errors keyed by each field's request member (wire maps a
// field whose member is named otherwise; nil when they all match). An explicit 422, not the 409
// of the error's conflict kind (preflight m2): the request is valid JSON the record cannot take.
// It reports false and writes nothing for any other error.
func WriteAlreadySet(w http.ResponseWriter, err error, wire map[string]string) bool {
	set, ok := errors.AsType[*completeness.AlreadySetError](err)
	if !ok {
		return false
	}
	members := make(map[string][]string, len(set.Fields))
	for _, f := range set.Fields {
		if name, renamed := wire[f]; renamed {
			f = name
		}
		members[f] = []string{ErrCodeFieldAlreadySet}
	}
	httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, ErrCodeFieldAlreadySet, members)
	return true
}
