package bulkimporthttp

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// maxRetryBody bounds a retry's body: a row id and a version. A larger body is no retry (400).
const maxRetryBody = 1 << 10

// The fixed texts of a retry's answers; they never echo the body or the error.
const (
	messageRetryBodyInvalid    = "the body is a retry: row_id and version, nothing else"
	messageInboxRowNotFound    = "no such row in the Import inbox for this import kind"
	messageInboxRowClosed      = "the row is no longer open in the Import inbox"
	messageInboxRowMoved       = "the row changed since it was read; read it again"
	messageInboxPayloadInvalid = "the held row is not a row of this kind; edit it in the Import inbox"
)

// Importable is the kinds the caller on ctx may import, in [bulkimport.Kinds] order
// (authn.ImportableKinds): a retry's cascade releases rows of these kinds only.
type Importable func(ctx context.Context) []bulkimport.Kind

// RetryFunc lands one retry of a per-row kind for tid, authored by actor, under the request's
// X-Command-Id: the kind's import command in retry mode (Import<Kind>Command{Retry: retry}).
type RetryFunc func(ctx context.Context, tid tenancy.ID, actor bulkimport.Actor, retry *bulkimport.RetryOf, commandID uuid.UUID) (bulkimport.LandingResult, error)

// retryBody is the body of a kind's retry (BulkRetryRequest): the held row, at the version the caller
// read. Version is a pointer so a missing one is refused rather than read as 0.
type retryBody struct {
	RowID   uuid.UUID `json:"row_id"`
	Version *int64    `json:"version"`
}

// retryAnswer is the 200 body of a retry (BulkRetryAnswer): the row's outcome as a chunk answers it.
type retryAnswer struct {
	ImportID uuid.UUID         `json:"import_id"`
	RowID    uuid.UUID         `json:"row_id"`
	Result   bulkimport.Landed `json:"result"`
}

// RetryHandler is every per-row kind's POST …/bulk/retry (design 2026-12-12 §4.2.3): the Import inbox
// row to land again, at the version the caller read, through the kind's own command (retry), which
// reads the held row and lands it under its import in a transaction of its own; the cascade keeps to
// the kinds the caller may import (importable). A retry spends none of the company's bulk budget.
//
// It answers 401 unauthenticated without a company or an author (caller); 400
// [bulkimport.ErrCodeInvalidRequest] for a body that is not exactly {row_id, version} (errors name a
// missing row_id or version as required, a negative version as invalid); 400
// [bulkimport.ErrCodeCommandIDRequired] without X-Command-Id (the idempotency middleware replays a
// repeat's stored 200). Then retry's refusals: 404 [bulkimport.ErrCodeInboxRowNotFound], 409
// [bulkimport.ErrCodeInboxRowClosed] or [bulkimport.ErrCodeVersionConflict], 422
// [bulkimport.ErrCodeInboxPayloadInvalid] (errors name the member), the bulk refusals of [WriteError]
// (a key another commit took is 409 import_conflict); anything else is a 500 internal_error, logged as
// what failed. Else 200 {import_id, row_id, result}.
func RetryHandler(log *slog.Logger, what string, caller Caller, importable Importable, retry RetryFunc) http.Handler {
	if log == nil || caller == nil || importable == nil || retry == nil {
		panic("bulkimporthttp: RetryHandler log, caller, importable and retry required")
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, actor, ok := caller(r.Context())
		if !ok || tid.IsZero() {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		body, ok := decodeRetry(w, r)
		if !ok {
			return
		}
		commandID := CommandIDOf(r)
		if commandID == uuid.Nil {
			WriteError(w, bulkimport.ErrCommandIDRequired)
			return
		}
		res, err := retry(r.Context(), tid, actor, &bulkimport.RetryOf{
			Rows:         []bulkimport.RowRef{{RowID: body.RowID, Version: *body.Version}},
			CascadeKinds: importable(r.Context()),
		}, commandID)
		if err != nil {
			writeRetryError(w, r, log, what, err)
			return
		}
		if len(res.Rows) != 1 {
			log.ErrorContext(r.Context(), what+": a retry of one row answered another count of rows", "rows", len(res.Rows))
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternal, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, retryAnswer{ImportID: res.ImportID, RowID: body.RowID, Result: res.Rows[0]})
	})
}

// decodeRetry reads the retry body strictly (one object of row_id and version, nothing else, within
// [maxRetryBody]), or answers 400 [bulkimport.ErrCodeInvalidRequest] and false.
func decodeRetry(w http.ResponseWriter, r *http.Request) (retryBody, bool) {
	var b retryBody
	var body io.Reader
	if r.Body != nil {
		body = http.MaxBytesReader(w, r.Body, maxRetryBody)
	}
	if err := decodeStrict(body, &b); err != nil {
		httpanswer.WriteProblem(w, http.StatusBadRequest, bulkimport.ErrCodeInvalidRequest, messageRetryBodyInvalid)
		return retryBody{}, false
	}
	errs := map[string][]string{}
	if b.RowID == uuid.Nil {
		errs["row_id"] = []string{bulkimport.CodeRequired}
	}
	switch {
	case b.Version == nil:
		errs["version"] = []string{bulkimport.CodeRequired}
	case *b.Version < 0:
		errs["version"] = []string{bulkimport.CodeInvalid}
	}
	if len(errs) > 0 {
		httpanswer.WriteFieldErrors(w, http.StatusBadRequest, bulkimport.ErrCodeInvalidRequest, errs)
		return retryBody{}, false
	}
	return b, true
}

// writeRetryError answers a failed retry: the held-row refusals, then the bulk refusals, else a
// logged 500 that names nothing of the error.
func writeRetryError(w http.ResponseWriter, r *http.Request, log *slog.Logger, what string, err error) {
	var payload *bulkimport.HeldPayloadError
	switch {
	case errors.Is(err, bulkimport.ErrHeldRowNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, bulkimport.ErrCodeInboxRowNotFound, messageInboxRowNotFound)
	case errors.Is(err, bulkimport.ErrHeldRowClosed):
		httpanswer.WriteProblem(w, http.StatusConflict, bulkimport.ErrCodeInboxRowClosed, messageInboxRowClosed)
	case errors.Is(err, bulkimport.ErrHeldRowMoved):
		httpanswer.WriteProblem(w, http.StatusConflict, bulkimport.ErrCodeVersionConflict, messageInboxRowMoved)
	case errors.As(err, &payload):
		httpanswer.WriteFieldProblem(w, http.StatusUnprocessableEntity, bulkimport.ErrCodeInboxPayloadInvalid, messageInboxPayloadInvalid,
			map[string][]string{payload.Field: {payload.Code}})
	case errors.Is(err, bulkimport.ErrHeldPayloadInvalid):
		httpanswer.WriteFieldProblem(w, http.StatusUnprocessableEntity, bulkimport.ErrCodeInboxPayloadInvalid, messageInboxPayloadInvalid,
			map[string][]string{bulkimport.FieldPayload: {bulkimport.CodeInvalid}})
	case WriteError(w, err):
	default:
		log.ErrorContext(r.Context(), what+" failed", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternal, "")
	}
}
