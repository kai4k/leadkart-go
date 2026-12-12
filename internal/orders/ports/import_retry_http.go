package ports

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/bulkimporthttp"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
)

// Wire codes of Orders' retry routes (design 2026-12-12 §4.2.3), the Import inbox's own.
const (
	errCodeInboxRowNotFound    = "inbox_row_not_found"
	errCodeInboxRowClosed      = "inbox_row_closed"
	errCodeInboxPayloadInvalid = "inbox_payload_invalid"
	errCodeRetryBodyInvalid    = "import_request_invalid"
	errCodeRetryInternal       = "internal_error"
	errCodeRetryUnauth         = "unauthenticated"
)

// maxRetryBody bounds a retry request: a row id and a version.
const maxRetryBody = 1 << 10

// retryRequest is the body of a kind's `POST …/bulk/retry`: the held row at the version the caller read.
// Version is a pointer so a missing one is refused rather than read as 0.
type retryRequest struct {
	RowID   uuid.UUID `json:"row_id"`
	Version *int64    `json:"version"`
}

// retryAnswer is the 200 body of a retry: the row's outcome as a chunk answers it.
type retryAnswer struct {
	ImportID uuid.UUID         `json:"import_id"`
	RowID    uuid.UUID         `json:"row_id"`
	Result   bulkimport.Landed `json:"result"`
}

// retryFunc lands the one held row of retry for tid, authored by actor, under commandID.
type retryFunc func(ctx context.Context, tid tenancy.ID, actor bulkimport.Actor, commandID uuid.UUID, retry *bulkimport.RetryOf) (bulkimport.LandingResult, error)

// handleRetry is a kind's POST …/bulk/retry (design 2026-12-12 §4.2.3): `{row_id, version}` with an
// X-Command-Id lands the Import inbox's held row through the kind's own import command, under the import
// that held it. The cascade a retry may release is the kinds the caller may import. It answers
// 200 {import_id, row_id, result}; 404 inbox_row_not_found (no such row, or another kind's), 409
// inbox_row_closed, version_conflict or import_conflict, 422 inbox_payload_invalid. The inbox row itself
// changes when the import log consumes the chunk's event.
func handleRetry(log *slog.Logger, what string, retry retryFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, actor, ok := authn.ImportCaller(r.Context())
		if !ok || tid.IsZero() {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeRetryUnauth, "")
			return
		}
		commandID := bulkimporthttp.CommandIDOf(r)
		if commandID == uuid.Nil {
			bulkimporthttp.WriteError(w, bulkimport.ErrCommandIDRequired)
			return
		}
		req, ok := readRetryRequest(w, r)
		if !ok {
			return
		}
		res, err := retry(r.Context(), tid, actor, commandID, &bulkimport.RetryOf{
			Rows: []bulkimport.RowRef{{RowID: req.RowID, Version: *req.Version}}, CascadeKinds: authn.ImportableKinds(r.Context())})
		if err != nil {
			writeRetryError(w, r, log, what, err)
			return
		}
		if len(res.Rows) != 1 {
			log.ErrorContext(r.Context(), what+": a retry of one row answered another count", "rows", len(res.Rows))
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeRetryInternal, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, retryAnswer{ImportID: res.ImportID, RowID: req.RowID, Result: res.Rows[0]})
	})
}

// readRetryRequest reads the body strictly: one object of exactly row_id and version.
func readRetryRequest(w http.ResponseWriter, r *http.Request) (retryRequest, bool) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRetryBody))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		bulkimporthttp.WriteError(w, err)
		return retryRequest{}, false
	}
	var req retryRequest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var fault string
	switch {
	case err != nil || dec.Decode(&req) != nil:
		fault = "body"
	case req.RowID == uuid.Nil:
		fault = "row_id"
	case req.Version == nil || *req.Version < 0:
		fault = "version"
	}
	if fault == "" {
		if _, extra := dec.Token(); !errors.Is(extra, io.EOF) {
			fault = "body"
		}
	}
	if fault != "" {
		httpanswer.WriteFieldErrors(w, http.StatusBadRequest, errCodeRetryBodyInvalid, map[string][]string{fault: {bulkimport.CodeInvalid}})
		return retryRequest{}, false
	}
	return req, true
}

// writeRetryError answers the refusals of a retry: the inbox row's own, then the bulk ones (a key another
// commit took meanwhile is 409 import_conflict), else a 500 that names nothing of the error.
func writeRetryError(w http.ResponseWriter, r *http.Request, log *slog.Logger, what string, err error) {
	var payload *command.PayloadError
	switch {
	case errors.Is(err, command.ErrHeldRowNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeInboxRowNotFound, "")
	case errors.Is(err, command.ErrHeldRowClosed):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeInboxRowClosed, "the row is resolved or dismissed already")
	case errors.Is(err, command.ErrHeldRowMoved):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeVersionConflict, "the row changed since it was read; read it again")
	case errors.As(err, &payload):
		httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, errCodeInboxPayloadInvalid, map[string][]string{payload.Field: {payload.Code}})
	case bulkimporthttp.WriteError(w, err):
	default:
		log.ErrorContext(r.Context(), what+" failed", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeRetryInternal, "")
	}
}

// handleRetryCustomerAccounts is POST /api/v1/orders/customer-accounts/bulk/retry.
func handleRetryCustomerAccounts(log *slog.Logger, h *command.ImportCustomerAccountsHandler) http.Handler {
	return handleRetry(log, "retry customer accounts", func(ctx context.Context, tid tenancy.ID, actor bulkimport.Actor, commandID uuid.UUID, retry *bulkimport.RetryOf) (bulkimport.LandingResult, error) {
		return h.Handle(ctx, command.ImportCustomerAccountsCommand{TenantID: tenant.ID(tid), Actor: actor, CommandID: commandID, Retry: retry})
	})
}

// handleRetryOpeningReceivables is POST /api/v1/orders/opening-receivables/bulk/retry.
func handleRetryOpeningReceivables(log *slog.Logger, h *command.ImportOpeningReceivablesHandler) http.Handler {
	return handleRetry(log, "retry opening receivables", func(ctx context.Context, tid tenancy.ID, actor bulkimport.Actor, commandID uuid.UUID, retry *bulkimport.RetryOf) (bulkimport.LandingResult, error) {
		return h.Handle(ctx, command.ImportOpeningReceivablesCommand{TenantID: tenant.ID(tid), Actor: actor, CommandID: commandID, Retry: retry})
	})
}
