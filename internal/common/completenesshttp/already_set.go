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
	writeFields(w, ErrCodeFieldAlreadySet, set.Fields, wire)
	return true
}

// ErrCodeFieldNotSet is a correction of a field the record does not have (a blank one is filled);
// errors names each such request member.
const ErrCodeFieldNotSet = "field_not_set"

// WriteNotSet answers 422 field_not_set when err is (or wraps) a [*completeness.NotSetError],
// errors keyed as [WriteAlreadySet] keys them. It reports false and writes nothing for any other
// error.
func WriteNotSet(w http.ResponseWriter, err error, wire map[string]string) bool {
	unset, ok := errors.AsType[*completeness.NotSetError](err)
	if !ok {
		return false
	}
	writeFields(w, ErrCodeFieldNotSet, unset.Fields, wire)
	return true
}

// writeFields answers 422 with code, errors keyed by each field's request member.
func writeFields(w http.ResponseWriter, code string, fields []string, wire map[string]string) {
	members := make(map[string][]string, len(fields))
	for _, f := range fields {
		if name, renamed := wire[f]; renamed {
			f = name
		}
		members[f] = []string{code}
	}
	httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, code, members)
}
