package bulkimporthttp_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/bulkimporthttp"
	"github.com/leadkart/leadkart-go/internal/common/idempotency"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// importable is the kinds the tests' caller may import.
var importable = []bulkimport.Kind{bulkimport.KindSuppliers, bulkimport.KindOpeningPayables}

func mayImport(context.Context) []bulkimport.Kind { return importable }

// retried is what one call of the retry under test saw.
type retried struct {
	tid       tenancy.ID
	actor     bulkimport.Actor
	retry     *bulkimport.RetryOf
	commandID uuid.UUID
}

// serveRetry sends body to a bulkimporthttp.RetryHandler over caller and a retry answering res and err,
// with the X-Command-Id given ("" for none), and answers the response and what the retry saw (nil when
// it was not called).
func serveRetry(t *testing.T, caller bulkimporthttp.Caller, res bulkimport.LandingResult, err error, body, commandID string) (*httptest.ResponseRecorder, *retried) {
	t.Helper()
	var seen *retried
	h := bulkimporthttp.RetryHandler(slog.New(slog.NewTextHandler(io.Discard, nil)), "retry suppliers row", caller, mayImport,
		func(_ context.Context, tid tenancy.ID, actor bulkimport.Actor, retry *bulkimport.RetryOf, cid uuid.UUID) (bulkimport.LandingResult, error) {
			seen = &retried{tid: tid, actor: actor, retry: retry, commandID: cid}
			return res, err
		})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/purchase/suppliers/bulk/retry", strings.NewReader(body))
	if commandID != "" {
		req.Header.Set(idempotency.CommandIDHeader, commandID)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec, seen
}

func retryBody(row uuid.UUID, version int64) string {
	return fmt.Sprintf(`{"row_id":%q,"version":%d}`, row, version)
}

// The row lands through the kind's own command, under the request's command id, cascading into the kinds
// the caller may import; the answer is the row's outcome as a chunk answers it.
func TestRetryHandler_AnswersTheLandedRow(t *testing.T) {
	t.Parallel()
	row, imp, cmd := uuid.New(), uuid.New(), uuid.New()
	landed := bulkimport.Landed{SourceKey: "S1", State: bulkimport.StateCreated, ID: "r1"}
	rec, seen := serveRetry(t, signedIn, bulkimport.LandingResult{ImportID: imp, Rows: []bulkimport.Landed{landed}}, nil, retryBody(row, 3), cmd.String())

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NotNil(t, seen)
	require.Equal(t, retried{tid: company, actor: author, commandID: cmd,
		retry: &bulkimport.RetryOf{Rows: []bulkimport.RowRef{{RowID: row, Version: 3}}, CascadeKinds: importable}}, *seen)
	var got struct {
		ImportID uuid.UUID         `json:"import_id"`
		RowID    uuid.UUID         `json:"row_id"`
		Result   bulkimport.Landed `json:"result"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Equal(t, imp, got.ImportID)
	require.Equal(t, row, got.RowID)
	require.Equal(t, landed, got.Result)
}

// What the route refuses before the command runs: no caller, a body that is no retry, no command id.
func TestRetryHandler_RefusesBeforeTheCommand(t *testing.T) {
	t.Parallel()
	row := uuid.New()
	for name, tc := range map[string]struct {
		caller  bulkimporthttp.Caller
		body    string
		command string
		status  int
		code    string
		errors  map[string][]string
	}{
		"no caller":          {anonymous, retryBody(row, 1), uuid.NewString(), http.StatusUnauthorized, "unauthenticated", nil},
		"no body":            {signedIn, ``, uuid.NewString(), http.StatusBadRequest, bulkimport.ErrCodeInvalidRequest, nil},
		"not json":           {signedIn, `{`, uuid.NewString(), http.StatusBadRequest, bulkimport.ErrCodeInvalidRequest, nil},
		"an unknown member":  {signedIn, `{"row_id":"` + row.String() + `","version":1,"x":1}`, uuid.NewString(), http.StatusBadRequest, bulkimport.ErrCodeInvalidRequest, nil},
		"two values":         {signedIn, retryBody(row, 1) + `{}`, uuid.NewString(), http.StatusBadRequest, bulkimport.ErrCodeInvalidRequest, nil},
		"over the limit":     {signedIn, `{"row_id":"` + row.String() + `","version":1` + strings.Repeat(" ", 2<<10) + `}`, uuid.NewString(), http.StatusBadRequest, bulkimport.ErrCodeInvalidRequest, nil},
		"no row, no version": {signedIn, `{}`, uuid.NewString(), http.StatusBadRequest, bulkimport.ErrCodeInvalidRequest, map[string][]string{"row_id": {"required"}, "version": {"required"}}},
		"a negative version": {signedIn, retryBody(row, -1), uuid.NewString(), http.StatusBadRequest, bulkimport.ErrCodeInvalidRequest, map[string][]string{"version": {"invalid"}}},
		"no command id":      {signedIn, retryBody(row, 1), "", http.StatusBadRequest, bulkimport.ErrCodeCommandIDRequired, map[string][]string{"X-Command-Id": {"required"}}},
	} {
		rec, seen := serveRetry(t, tc.caller, bulkimport.LandingResult{}, nil, tc.body, tc.command)
		require.Equal(t, tc.status, rec.Code, name)
		p := readProblem(t, rec)
		require.Equal(t, tc.code, p.Error, name)
		require.Equal(t, tc.errors, p.Errors, name)
		require.Nil(t, seen, name)
	}
}

// The command's refusals, each with its code; anything else is a 500 that names nothing of the error.
func TestRetryHandler_AnswersTheCommandsRefusals(t *testing.T) {
	t.Parallel()
	wrapped := func(err error) error { return fmt.Errorf("import suppliers: retry: %w", err) }
	for name, tc := range map[string]struct {
		err    error
		status int
		code   string
		errors map[string][]string
	}{
		"not found":               {wrapped(bulkimport.ErrHeldRowNotFound), http.StatusNotFound, bulkimport.ErrCodeInboxRowNotFound, nil},
		"closed":                  {wrapped(bulkimport.ErrHeldRowClosed), http.StatusConflict, bulkimport.ErrCodeInboxRowClosed, nil},
		"moved":                   {wrapped(bulkimport.ErrHeldRowMoved), http.StatusConflict, bulkimport.ErrCodeVersionConflict, nil},
		"payload, a member":       {wrapped(&bulkimport.HeldPayloadError{Field: "gstin", Code: bulkimport.CodeUnknownField}), http.StatusUnprocessableEntity, bulkimport.ErrCodeInboxPayloadInvalid, map[string][]string{"gstin": {"unknown_field"}}},
		"payload, bare":           {wrapped(bulkimport.ErrHeldPayloadInvalid), http.StatusUnprocessableEntity, bulkimport.ErrCodeInboxPayloadInvalid, map[string][]string{"payload": {"invalid"}}},
		"a key taken":             {wrapped(bulkimport.ErrConflict), http.StatusConflict, bulkimport.ErrCodeConflict, nil},
		"the command wants an id": {wrapped(bulkimport.ErrCommandIDRequired), http.StatusBadRequest, bulkimport.ErrCodeCommandIDRequired, map[string][]string{"X-Command-Id": {"required"}}},
		"the store is down":       {errors.New("pool closed"), http.StatusInternalServerError, "internal_error", nil},
	} {
		rec, seen := serveRetry(t, signedIn, bulkimport.LandingResult{}, tc.err, retryBody(uuid.New(), 1), uuid.NewString())
		require.NotNil(t, seen, name)
		require.Equal(t, tc.status, rec.Code, name)
		p := readProblem(t, rec)
		require.Equal(t, tc.code, p.Error, name)
		require.Equal(t, tc.errors, p.Errors, name)
		require.NotContains(t, rec.Body.String(), "pool closed", name)
	}
}

// A retry of one row that answers another count of rows is the command's fault: a 500.
func TestRetryHandler_OneRowAnswersOneRow(t *testing.T) {
	t.Parallel()
	for _, rows := range [][]bulkimport.Landed{nil, {{State: bulkimport.StateCreated}, {State: bulkimport.StateCreated}}} {
		rec, _ := serveRetry(t, signedIn, bulkimport.LandingResult{ImportID: uuid.New(), Rows: rows}, nil, retryBody(uuid.New(), 1), uuid.NewString())
		require.Equal(t, http.StatusInternalServerError, rec.Code)
		require.Equal(t, "internal_error", readProblem(t, rec).Error)
	}
}

func TestRetryHandler_PanicsWithoutItsParts(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	retry := func(context.Context, tenancy.ID, bulkimport.Actor, *bulkimport.RetryOf, uuid.UUID) (bulkimport.LandingResult, error) {
		return bulkimport.LandingResult{}, nil
	}
	require.Panics(t, func() { bulkimporthttp.RetryHandler(nil, "x", signedIn, mayImport, retry) })
	require.Panics(t, func() { bulkimporthttp.RetryHandler(log, "x", nil, mayImport, retry) })
	require.Panics(t, func() { bulkimporthttp.RetryHandler(log, "x", signedIn, nil, retry) })
	require.Panics(t, func() { bulkimporthttp.RetryHandler(log, "x", signedIn, mayImport, nil) })
}
