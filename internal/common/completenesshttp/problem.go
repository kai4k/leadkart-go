// Package completenesshttp is the HTTP side of [completeness]: the one 422 problem of an action
// stopped by a missing field (missing_field) and of a fill of a field already set
// (field_already_set). Ports import it; domains import only completeness, which stays stdlib-pure.
package completenesshttp

import (
	"errors"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
)

// ErrCodeMissingField is the machine code of an action stopped by a missing field. It replaces
// the per-field codes (product_hsn_missing, customer_state_missing, company_gstin_missing).
const ErrCodeMissingField = "missing_field"

// missing is the problem member naming the record and the field.
type missing struct {
	Kind       completeness.Kind   `json:"kind"`
	RecordID   string              `json:"record_id"`
	RecordName string              `json:"record_name"`
	Field      string              `json:"field"`
	Action     completeness.Action `json:"action"`
}

// problem is the 422 missing_field body: the RFC 9457 members and "missing".
type problem struct {
	httpanswer.Problem
	Missing missing `json:"missing"`
}

// WriteProblem answers 422 missing_field when err is (or wraps) a [*completeness.MissingError],
// with the member "missing": {kind, record_id, record_name, field, action}, plus errors{Path:
// ["missing_field"]} when Path is set; it reports false and writes nothing for any other error.
func WriteProblem(w http.ResponseWriter, err error) bool {
	m, ok := errors.AsType[*completeness.MissingError](err)
	if !ok {
		return false
	}
	p := httpanswer.NewProblem(http.StatusUnprocessableEntity, ErrCodeMissingField, message(m))
	if m.Path != "" {
		p.Errors = map[string][]string{m.Path: {ErrCodeMissingField}}
	}
	httpanswer.WriteJSON(w, http.StatusUnprocessableEntity, problem{Problem: p, Missing: missing{
		Kind: m.Kind, RecordID: m.RecordID, RecordName: m.RecordName, Field: m.Field, Action: m.Action,
	}})
	return true
}

// message is the human text: what to add to which record to do what.
func message(m *completeness.MissingError) string {
	return "add " + m.Field + " to " + m.RecordName + " to continue " + string(m.Action)
}
