package bulkimport

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/httpmw"
	"github.com/leadkart/leadkart-go/internal/common/humantext"
)

// messageMalformed is the fixed text of a body that is not a chunk; it never echoes the body.
const messageMalformed = "the body is not an import chunk: dry_run, import_id, file_name, last_chunk and rows, each row with only its kind's fields"

// Decode reads one chunk from the request body, or answers the refusal and false: 413
// [ErrCodeTooLarge] for a body over the chain's limit (Decode applies
// [httpmw.DefaultMaxBodyBytes] itself too, so a route without the chain's limit is still bounded), 400 [ErrCodeInvalidRequest] for a body
// that is not exactly one JSON chunk (unknown members anywhere, rows included, are refused),
// and 400 [ErrCodeInvalidRequest] naming the fields at fault: import_id missing or zero,
// file_name blank, over [MaxFileNameRunes] runes or holding a refused character
// (humantext), rows empty or more than [MaxRows]. The file name comes back trimmed.
func Decode[R any](w http.ResponseWriter, r *http.Request) (Request[R], bool) { // arch-test:bare-any-generic — see Request.
	var req Request[R]
	if !readChunk(w, r, &req) {
		return Request[R]{}, false
	}
	req.FileName = strings.TrimSpace(req.FileName)
	if errs := boundsErrors(req.ImportID, req.FileName, len(req.Rows)); len(errs) > 0 {
		httpanswer.WriteFieldErrors(w, http.StatusBadRequest, ErrCodeInvalidRequest, errs)
		return Request[R]{}, false
	}
	return req, true
}

// readChunk decodes the body strictly into v under the body limit, or answers 413 / 400 and false.
func readChunk(w http.ResponseWriter, r *http.Request, v any) bool {
	var body io.Reader
	if r.Body != nil {
		body = http.MaxBytesReader(w, r.Body, httpmw.DefaultMaxBodyBytes)
	}
	if err := decodeStrict(body, v); err != nil {
		if !WriteError(w, err) {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidRequest, messageMalformed)
		}
		return false
	}
	return true
}

// errTrailingData is a body that holds more than the one JSON chunk.
var errTrailingData = errors.New("bulk import: data after the chunk")

// decodeStrict decodes exactly one JSON value into v, refusing unknown members.
func decodeStrict(body io.Reader, v any) error {
	if body == nil {
		return io.ErrUnexpectedEOF
	}
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	var extra json.RawMessage
	switch err := dec.Decode(&extra); {
	case errors.Is(err, io.EOF):
		return nil
	case err != nil:
		return err // a read past the limit stays a MaxBytesError
	}
	return errTrailingData
}

// boundsErrors is the field errors of a decoded chunk; empty when it is within bounds.
func boundsErrors(importID uuid.UUID, fileName string, rows int) map[string][]string {
	errs := map[string][]string{}
	if importID == uuid.Nil {
		errs["import_id"] = []string{CodeRequired}
	}
	switch {
	case fileName == "":
		errs["file_name"] = []string{CodeRequired}
	case utf8.RuneCountInString(fileName) > MaxFileNameRunes:
		errs["file_name"] = []string{CodeTooLong}
	default:
		var he *humantext.Error
		if errors.As(humantext.Check("file_name", fileName), &he) {
			errs["file_name"] = []string{he.WireCode()}
		}
	}
	switch {
	case rows == 0:
		errs["rows"] = []string{CodeRequired}
	case rows > MaxRows:
		errs["rows"] = []string{CodeTooMany}
	}
	return errs
}
