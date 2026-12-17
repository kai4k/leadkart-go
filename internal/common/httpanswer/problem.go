package httpanswer

import (
	"encoding/json"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
)

// Problem is the RFC 9457 problem body every module answers an error with, in the shape the
// web parses: type, title and status per the RFC, detail the human text, the two LeadKart
// members error (the machine code) and message (the same human text), and errors, the RFC's
// field-level extension (field name to its messages) a refusal that names its fields carries.
type Problem struct {
	Type    string              `json:"type"`
	Title   string              `json:"title"`
	Status  int                 `json:"status"`
	Detail  string              `json:"detail,omitzero"`
	Error   string              `json:"error"`
	Message string              `json:"message,omitzero"`
	Errors  map[string][]string `json:"errors,omitzero"`
}

// problemTypeBase prefixes the error code to form the problem type URI.
const problemTypeBase = "https://leadkart.api/errors/"

// ProblemType is the RFC 9457 type URI of an error code, for a module whose refusal carries
// members of its own and so composes its own envelope (see [WriteJSON]).
func ProblemType(code string) string { return problemTypeBase + code }

// ErrCodeInvalidPageSize is the machine code of a page_size that is not a positive integer.
const ErrCodeInvalidPageSize = "invalid_page_size"

// ErrCodeInvalidID is the machine code of a query or path id that is not a UUID.
const ErrCodeInvalidID = "invalid_id"

// WriteJSON writes body as JSON with status. A module whose refusal carries members of its own
// (an RFC 9457 extension: a retry count, the stored version) composes its own envelope and
// writes it here; the rest use [WriteProblem].
func WriteJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// WriteProblem writes the problem body of code with status; message is the human text
// (empty leaves detail and message out).
func WriteProblem(w http.ResponseWriter, status int, code, message string) {
	WriteFieldProblem(w, status, code, message, nil)
}

// WriteFieldProblem is [WriteProblem] with the field-level errors extension (key = the JSON
// field name, value = its messages); nil errs leaves it out.
func WriteFieldProblem(w http.ResponseWriter, status int, code, message string, errs map[string][]string) {
	p := NewProblem(status, code, message)
	p.Errors = errs
	WriteJSON(w, status, p)
}

// NewProblem is the problem body of code with status, for a module whose refusal carries
// members of its own: it embeds the Problem in its envelope and writes it with [WriteJSON], so
// the RFC members are built in one place.
func NewProblem(status int, code, message string) Problem {
	return Problem{
		Type: problemTypeBase + code, Title: http.StatusText(status), Status: status,
		Detail: message, Error: code, Message: message,
	}
}

// MessageFieldsInvalid is the fixed human text of a refusal that names its fields.
const MessageFieldsInvalid = "one or more fields are invalid; see errors"

// WriteFieldErrors writes the refusal of code with status that names the fields at fault:
// [MessageFieldsInvalid] and the errors extension.
func WriteFieldErrors(w http.ResponseWriter, status int, code string, errs map[string][]string) {
	WriteFieldProblem(w, status, code, MessageFieldsInvalid, errs)
}

// PageSize parses a list's raw page_size value by the one rule of every list
// ([pagination.ParsePageSize]): blank is 0 (the query handler clamps it to the default), a
// positive integer is passed on; anything else answers 400 invalid_page_size and false.
func PageSize(w http.ResponseWriter, raw string) (int, bool) {
	n, err := pagination.ParsePageSize(raw)
	if err != nil {
		WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidPageSize, err.Error())
		return 0, false
	}
	return n, true
}

// QueryID reads an optional id from a list's query value raw ("" is no filter) by the one rule of every query id: read
// canonical ([ids.Canonical]: an upper-case UUID names the same record); anything else answers 400 invalid_id naming
// the parameter and false.
func QueryID(w http.ResponseWriter, name, raw string) (string, bool) {
	if raw == "" {
		return "", true
	}
	id, err := ids.Canonical(raw)
	if err != nil {
		WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidID, name+" must be a UUID")
		return "", false
	}
	return id, true
}

// PathID reads the request's path value name by the same rule: canonical ([ids.Canonical]); anything else answers 400
// invalid_id naming the value and false.
func PathID(w http.ResponseWriter, r *http.Request, name string) (string, bool) {
	id, err := ids.Canonical(r.PathValue(name))
	if err != nil {
		WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidID, name+" must be a UUID")
		return "", false
	}
	return id, true
}
