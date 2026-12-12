package ports

import (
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
	"github.com/leadkart/leadkart-go/internal/common/httpmw"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
)

// The retry answers of an Import inbox row (design 2026-12-12 §4.2.3), wire-stable.
const (
	errCodeInboxRowNotFound    = "inbox_row_not_found"
	errCodeInboxRowClosed      = "inbox_row_closed"
	errCodeVersionConflict     = "version_conflict"
	errCodeInboxPayloadInvalid = "inbox_payload_invalid"

	messageRetryBodyInvalid    = "the body is a retry: row_id and version, nothing else"
	messageInboxRowNotFound    = "no such row in the Import inbox for this import kind"
	messageInboxRowClosed      = "the row is no longer open in the Import inbox"
	messageInboxRowMoved       = "the row changed since it was read; read it again"
	messageInboxPayloadInvalid = "the held row is not a row of this kind; edit it in the Import inbox"

	retryFieldRowID   = "row_id"
	retryFieldVersion = "version"
	retryRequired     = "required"
	retryInvalid      = "invalid"
)

// importPermission is the permission that runs each kind's import, the one a caller must hold for the
// retry of a row to cascade into that kind (the kinds the caller may import, design §4.2.3).
var importPermission = map[bulkimport.Kind]string{
	bulkimport.KindUsers:              permission.IdentityPermissions.Users.Import,
	bulkimport.KindSuppliers:          permission.IdentityPermissions.Purchase.Suppliers.Import,
	bulkimport.KindProducts:           permission.IdentityPermissions.Inventory.Catalog.Import,
	bulkimport.KindBatches:            permission.IdentityPermissions.Inventory.Catalog.Import,
	bulkimport.KindCustomers:          permission.IdentityPermissions.Crm.Customers.Import,
	bulkimport.KindCustomerAccounts:   permission.IdentityPermissions.Orders.Customers.Import,
	bulkimport.KindOpeningReceivables: permission.IdentityPermissions.Orders.Customers.Import,
	bulkimport.KindOpeningPayables:    permission.IdentityPermissions.Purchase.Suppliers.Import,
}

// cascadeKinds are the kinds the caller on ctx may import: the kinds whose held rows a retry may release
// next. Always the same order (the product's).
func cascadeKinds(ctx context.Context) []bulkimport.Kind {
	var out []bulkimport.Kind
	for _, k := range bulkimport.Kinds() {
		if perm, ok := importPermission[k]; ok && authn.Satisfies(ctx, perm) {
			out = append(out, k)
		}
	}
	return out
}

// retryBody is the body of a kind's retry (BulkRetryRequest): the held row, at the version the caller read.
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

// retryFunc lands one retry of a kind: its command with the held rows named, answering how they landed.
type retryFunc func(ctx context.Context, tid tenant.ID, actor bulkimport.Actor, retry bulkimport.RetryOf, commandID uuid.UUID) (bulkimport.LandingResult, error)

// handleRetry is a kind's POST …/bulk/retry (design §4.2.3): the Import inbox row to land again, at the version
// the caller read. The kind's own command reads the held row and lands its payload under the row's import
// (in a transaction of its own), so the retry spends none of the company's budget. X-Command-Id is required
// (400 without it; the idempotency middleware replays the stored 200 to a repeat). 404 inbox_row_not_found (no
// such row, or another kind's), 409 inbox_row_closed, version_conflict or import_conflict, 422
// inbox_payload_invalid; else 200 {import_id, row_id, result}.
func handleRetry(log *slog.Logger, what string, land retryFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, actor, ok := authn.ImportCaller(r.Context())
		if !ok || tid.IsZero() {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		body, ok := decodeRetry(w, r)
		if !ok {
			return
		}
		commandID := bulkimporthttp.CommandIDOf(r)
		if commandID == uuid.Nil {
			bulkimporthttp.WriteError(w, bulkimport.ErrCommandIDRequired)
			return
		}
		res, err := land(r.Context(), tenantOf(tid), actor, bulkimport.RetryOf{
			Rows:         []bulkimport.RowRef{{RowID: body.RowID, Version: *body.Version}},
			CascadeKinds: cascadeKinds(r.Context()),
		}, commandID)
		if err != nil {
			writeRetryError(w, r, log, what, err)
			return
		}
		if len(res.Rows) != 1 {
			log.ErrorContext(r.Context(), what+": a retry of one row answered another count of rows", "rows", len(res.Rows))
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, retryAnswer{ImportID: res.ImportID, RowID: body.RowID, Result: res.Rows[0]})
	})
}

// tenantOf is the effective company as the commands name it.
func tenantOf(tid tenancy.ID) tenant.ID { return tenant.ID(tid) }

// decodeRetry reads the retry body strictly (no unknown member, both members present), or answers 400
// import_request_invalid and false.
func decodeRetry(w http.ResponseWriter, r *http.Request) (retryBody, bool) {
	var b retryBody
	var body io.Reader = http.NoBody
	if r.Body != nil {
		body = http.MaxBytesReader(w, r.Body, httpmw.DefaultMaxBodyBytes)
	}
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&b); err != nil || dec.More() {
		httpanswer.WriteProblem(w, http.StatusBadRequest, bulkimport.ErrCodeInvalidRequest, messageRetryBodyInvalid)
		return retryBody{}, false
	}
	errs := map[string][]string{}
	if b.RowID == uuid.Nil {
		errs[retryFieldRowID] = []string{retryRequired}
	}
	switch {
	case b.Version == nil:
		errs[retryFieldVersion] = []string{retryRequired}
	case *b.Version < 0:
		errs[retryFieldVersion] = []string{retryInvalid}
	}
	if len(errs) > 0 {
		httpanswer.WriteFieldErrors(w, http.StatusBadRequest, bulkimport.ErrCodeInvalidRequest, errs)
		return retryBody{}, false
	}
	return b, true
}

// writeRetryError answers a failed retry: the inbox refusals of its command, then the bulk refusals
// (a conflict is 409 import_conflict), else a logged 500.
func writeRetryError(w http.ResponseWriter, r *http.Request, log *slog.Logger, what string, err error) {
	switch {
	case errors.Is(err, command.ErrHeldRowNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeInboxRowNotFound, messageInboxRowNotFound)
	case errors.Is(err, command.ErrHeldRowClosed):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeInboxRowClosed, messageInboxRowClosed)
	case errors.Is(err, command.ErrHeldRowMoved):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeVersionConflict, messageInboxRowMoved)
	case errors.Is(err, command.ErrHeldPayloadInvalid):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeInboxPayloadInvalid, messageInboxPayloadInvalid)
	case bulkimporthttp.WriteError(w, err):
	default:
		log.ErrorContext(r.Context(), what+" failed", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
	}
}

// retrySuppliers is the suppliers kind's retry: its command with the held row named.
func retrySuppliers(h *command.ImportSuppliersHandler) retryFunc {
	return func(ctx context.Context, tid tenant.ID, actor bulkimport.Actor, retry bulkimport.RetryOf, commandID uuid.UUID) (bulkimport.LandingResult, error) {
		return h.Handle(ctx, command.ImportSuppliersCommand{TenantID: tid, Actor: actor, CommandID: commandID, Retry: &retry})
	}
}

// retryOpeningPayables is the opening_payables kind's retry.
func retryOpeningPayables(h *command.ImportOpeningPayableRowsHandler) retryFunc {
	return func(ctx context.Context, tid tenant.ID, actor bulkimport.Actor, retry bulkimport.RetryOf, commandID uuid.UUID) (bulkimport.LandingResult, error) {
		return h.Handle(ctx, command.ImportOpeningPayableRowsCommand{TenantID: tid, Actor: actor, CommandID: commandID, Retry: &retry})
	}
}

// What a failed retry logs.
const (
	retrySuppliersWhat       = "purchase: retry suppliers import row"
	retryOpeningPayablesWhat = "purchase: retry opening payables import row"
)
