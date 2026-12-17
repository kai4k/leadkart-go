package httpanswer

import (
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
)

// ErrCodeValidationFailed is the machine code of a refusal that names the fields at fault.
const ErrCodeValidationFailed = "validation_failed"

// WriteInputRefusal answers a refused input the one way every module does and reports whether it answered: a
// text past its limit is 422 with its own field-named code (<field>_too_long, <field>_invalid_characters); a field
// refusal ([fieldcheck.Error]) is 422 validation_failed with errors[field] = [code]. A port calls it after its own
// specific sentinels and before an aggregate's bare invalid class.
func WriteInputRefusal(w http.ResponseWriter, err error) bool {
	if te, ok := textlimit.Of(err); ok {
		WriteProblem(w, http.StatusUnprocessableEntity, te.Code(), te.Error())
		return true
	}
	if fe, ok := fieldcheck.Of(err); ok {
		WriteFieldProblem(w, http.StatusUnprocessableEntity, ErrCodeValidationFailed, err.Error(), map[string][]string{fe.Field: {fe.Code}})
		return true
	}
	return false
}
