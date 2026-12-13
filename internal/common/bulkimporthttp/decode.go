package bulkimporthttp

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/httpmw"
	"github.com/leadkart/leadkart-go/internal/common/humantext"
)

// messageMalformed is the fixed text of a body that is not a chunk; it never echoes the body.
const messageMalformed = "the body is not an import chunk: dry_run, import_id, file_name, last_chunk and rows, each row with only its kind's fields"

// Decode reads one chunk from the request body, or answers the refusal and false: 413
// [bulkimport.ErrCodeTooLarge] for a body over the chain's limit (Decode applies
// [httpmw.DefaultMaxBodyBytes] itself too, so a route without the chain's limit is still bounded), 400 [bulkimport.ErrCodeInvalidRequest] for a body
// that is not exactly one JSON chunk (unknown members anywhere, rows included, are refused),
// and 400 [bulkimport.ErrCodeInvalidRequest] naming the fields at fault: import_id missing or zero,
// file_name blank, over [bulkimport.MaxFileNameRunes] runes or holding a refused character
// (humantext), rows empty or more than [bulkimport.MaxRows]. The file name comes back trimmed.
func Decode[R any](w http.ResponseWriter, r *http.Request) (bulkimport.Request[R], bool) { // arch-test:bare-any-generic — see bulkimport.Request.
	var req bulkimport.Request[R]
	if !readChunk(w, r, &req) {
		return bulkimport.Request[R]{}, false
	}
	req.FileName = strings.TrimSpace(req.FileName)
	if errs := boundsErrors(req.ImportID, req.FileName, len(req.Rows)); len(errs) > 0 {
		httpanswer.WriteFieldErrors(w, http.StatusBadRequest, bulkimport.ErrCodeInvalidRequest, errs)
		return bulkimport.Request[R]{}, false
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
			httpanswer.WriteProblem(w, http.StatusBadRequest, bulkimport.ErrCodeInvalidRequest, messageMalformed)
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
		errs["import_id"] = []string{bulkimport.CodeRequired}
	}
	switch {
	case fileName == "":
		errs["file_name"] = []string{bulkimport.CodeRequired}
	case utf8.RuneCountInString(fileName) > bulkimport.MaxFileNameRunes:
		errs["file_name"] = []string{bulkimport.CodeTooLong}
	default:
		var he *humantext.Error
		if errors.As(humantext.Check("file_name", fileName), &he) {
			errs["file_name"] = []string{he.WireCode()}
		}
	}
	switch {
	case rows == 0:
		errs["rows"] = []string{bulkimport.CodeRequired}
	case rows > bulkimport.MaxRows:
		errs["rows"] = []string{bulkimport.CodeTooMany}
	}
	return errs
}

// DecodeLanding reads one chunk of a per-row kind with [Decode]'s answers and bounds, except that a
// dry run may leave import_id out: newImportID then mints it. A commit without one is 400
// [bulkimport.ErrCodeInvalidRequest] errors{import_id:["required"]}. assume_keys is refused
// (errors{assume_keys:["invalid"]}) on a commit or for a kind outside [bulkimport.Kinds], and over
// [bulkimport.MaxAssumeKeys] keys in all is errors{assume_keys:["too_many"]}; assume_taken (dry run or commit)
// is refused as [assumeTakenError] says (errors{assume_taken:[...]}).
func DecodeLanding[R any](w http.ResponseWriter, r *http.Request, newImportID func() uuid.UUID) (bulkimport.LandingRequest[R], bool) { // arch-test:bare-any-generic — see bulkimport.LandingRequest.
	var req bulkimport.LandingRequest[R]
	if !readChunk(w, r, &req) {
		return bulkimport.LandingRequest[R]{}, false
	}
	req.FileName = strings.TrimSpace(req.FileName)
	if req.DryRun && req.ImportID == uuid.Nil {
		req.ImportID = newImportID()
	}
	errs := boundsErrors(req.ImportID, req.FileName, len(req.Rows))
	if code := assumeKeysError(req.DryRun, req.AssumeKeys); code != "" {
		errs["assume_keys"] = []string{code}
	}
	if code := assumeTakenError(req.AssumeTaken); code != "" {
		errs["assume_taken"] = []string{code}
	}
	if len(errs) > 0 {
		httpanswer.WriteFieldErrors(w, http.StatusBadRequest, bulkimport.ErrCodeInvalidRequest, errs)
		return bulkimport.LandingRequest[R]{}, false
	}
	return req, true
}

// assumeTakenError is the code of an assume_taken the request may not carry; "" when it is fine: over
// [bulkimport.MaxAssumeTaken] values is too_many, a value over [bulkimport.MaxTakenValueBytes] too_long, an
// empty value or a source key no row can carry ([bulkimport.SourceKeyCode]) invalid. A dry run and a commit
// may both carry it.
func assumeTakenError(taken map[string]string) string {
	if len(taken) > bulkimport.MaxAssumeTaken {
		return bulkimport.CodeTooMany
	}
	for v, key := range taken {
		if len(v) > bulkimport.MaxTakenValueBytes {
			return bulkimport.CodeTooLong
		}
		if v == "" || bulkimport.SourceKeyCode(key) != "" {
			return bulkimport.CodeInvalid
		}
	}
	return ""
}

// assumeKeysError is the code of an assume_keys the request may not carry; "" when it is fine.
func assumeKeysError(dryRun bool, keys map[bulkimport.Kind][]string) string {
	if len(keys) == 0 {
		return ""
	}
	n := 0
	for k, ks := range keys {
		if _, ok := bulkimport.ParseKind(string(k)); !ok || !dryRun {
			return bulkimport.CodeInvalid
		}
		n += len(ks)
	}
	if n > bulkimport.MaxAssumeKeys {
		return bulkimport.CodeTooMany
	}
	return ""
}
