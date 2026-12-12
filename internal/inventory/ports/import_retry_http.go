package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/bulkimporthttp"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
)

// The codes of a retry's refusals (the Import inbox's, ADR 0081).
const (
	// ErrCodeInboxRowNotFound: no held row of the company and the route's kind has that id.
	ErrCodeInboxRowNotFound = "inbox_row_not_found"
	// ErrCodeInboxRowClosed: the row is resolved or dismissed already.
	ErrCodeInboxRowClosed = "inbox_row_closed"
	// ErrCodeVersionConflict: the row changed since the caller read it.
	ErrCodeVersionConflict = "version_conflict"
	// ErrCodeInboxPayloadInvalid: the held payload is not the kind's row.
	ErrCodeInboxPayloadInvalid = "inbox_payload_invalid"
)

// RetryRowRequest is the body of POST /api/v1/inventory/{products,batches}/bulk/retry: the held row
// and the version the caller read it at.
type RetryRowRequest struct {
	RowID   uuid.UUID `json:"row_id"`
	Version *int64    `json:"version"`
}

// RetryRowAnswer is the 200 body of a retry: the import that held the row and how the row landed.
type RetryRowAnswer struct {
	ImportID uuid.UUID         `json:"import_id"`
	RowID    uuid.UUID         `json:"row_id"`
	Result   bulkimport.Landed `json:"result"`
}

// retryFunc is a kind's retry of one held row (its import handler's RetryHeld).
type retryFunc func(ctx context.Context, cmd command.RetryHeldCommand) (command.RetryHeldResult, error)

// cascadeKinds are the kinds this module's retry may cascade into: the catalogue kinds, which share
// the route's own permission.
var cascadeKinds = []bulkimport.Kind{bulkimport.KindProducts, bulkimport.KindBatches}

// handleRetryHeld is the retry route of one catalogue kind: it lands the held row again through the
// kind's import in the module's own transaction, as part of the import that held it (design
// 2026-12-12 §4.2.3). X-Command-Id is required (400 import_command_id_required); 404
// inbox_row_not_found, 409 inbox_row_closed / version_conflict / import_conflict, 422
// inbox_payload_invalid; 200 {import_id, row_id, result}.
func handleRetryHeld(log *slog.Logger, what string, retry retryFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, actor, ok := authn.ImportCaller(r.Context())
		if !ok || tid.IsZero() {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		var req RetryRowRequest
		if !decodeStrict(w, r, &req) {
			return
		}
		if req.RowID == uuid.Nil || req.Version == nil {
			fields := map[string][]string{}
			if req.RowID == uuid.Nil {
				fields["row_id"] = []string{bulkimport.CodeRequired}
			}
			if req.Version == nil {
				fields["version"] = []string{bulkimport.CodeRequired}
			}
			httpanswer.WriteFieldErrors(w, http.StatusBadRequest, ErrCodeInvalidBody, fields)
			return
		}
		commandID := bulkimporthttp.CommandIDOf(r)
		if commandID == uuid.Nil {
			bulkimporthttp.WriteError(w, bulkimport.ErrCommandIDRequired)
			return
		}
		out, err := retry(r.Context(), command.RetryHeldCommand{TenantID: tenant.ID(tid), Actor: actor, RowID: req.RowID,
			Version: *req.Version, CascadeKinds: cascadeKinds, CommandID: commandID})
		if err != nil {
			writeRetryError(w, r, log, what, err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, RetryRowAnswer{ImportID: out.ImportID, RowID: out.RowID, Result: out.Row})
	})
}

// writeRetryError answers a retry's refusal; anything else is a logged 500.
func writeRetryError(w http.ResponseWriter, r *http.Request, log *slog.Logger, what string, err error) {
	var payload *command.PayloadError
	switch {
	case errors.Is(err, command.ErrInboxRowNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeInboxRowNotFound, "")
	case errors.Is(err, command.ErrInboxRowClosed):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeInboxRowClosed, "")
	case errors.Is(err, command.ErrVersionConflict):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeVersionConflict, "")
	case errors.As(err, &payload):
		httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, ErrCodeInboxPayloadInvalid, map[string][]string{payload.Field: {payload.Code}})
	case bulkimporthttp.WriteError(w, err):
	default:
		log.ErrorContext(r.Context(), what+" failed", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
	}
}
