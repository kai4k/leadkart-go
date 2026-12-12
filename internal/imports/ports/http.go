package ports

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/imports/app"
	"github.com/leadkart/leadkart-go/internal/imports/app/query"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
)

// Wire codes of the import log's answers.
const (
	// ErrCodeInvalidFilter — `kind` is missing or not an import kind.
	ErrCodeInvalidFilter = "invalid_filter"
	// ErrCodeImportKindUnavailable — a kind whose import is not built yet (no permission reads it).
	ErrCodeImportKindUnavailable = "import_kind_unavailable"
	// ErrCodeForbidden — the caller may not read imports of that kind.
	ErrCodeForbidden = "forbidden"
	// ErrCodeInvalidCursor — a cursor this API did not issue.
	ErrCodeInvalidCursor = "invalid_cursor"
	// ErrCodeInvalidImportID — `{importId}` is not a UUID.
	ErrCodeInvalidImportID = "invalid_import_id"
	// ErrCodeImportNotFound — no import of the company with that id that the caller may read.
	ErrCodeImportNotFound = "import_not_found"
	// ErrCodeUnauthenticated — no effective company on the request.
	ErrCodeUnauthenticated = "unauthenticated"
	// ErrCodeInternalError — anything else.
	ErrCodeInternalError = "internal_error"
)

// kindPermission is the permission that reads each kind's imports: the one that runs them (design D5).
// Every kind has one; a kind with no entry would answer 400 import_kind_unavailable. The workbook kinds
// (ADR 0081) read by their module's import permission.
var kindPermission = map[bulkimport.Kind]string{
	bulkimport.KindUsers:              permission.IdentityPermissions.Users.Import,
	bulkimport.KindSuppliers:          permission.IdentityPermissions.Purchase.Suppliers.Import,
	bulkimport.KindProducts:           permission.IdentityPermissions.Inventory.Catalog.Import,
	bulkimport.KindBatches:            permission.IdentityPermissions.Inventory.Catalog.Import,
	bulkimport.KindCustomers:          permission.IdentityPermissions.Crm.Customers.Import,
	bulkimport.KindCustomerAccounts:   permission.IdentityPermissions.Orders.Customers.Import,
	bulkimport.KindOpeningReceivables: permission.IdentityPermissions.Orders.Customers.Import,
	bulkimport.KindOpeningPayables:    permission.IdentityPermissions.Purchase.Suppliers.Import,
}

// AddRoutes registers the import log's HTTP reads and the import inbox (ADR 0081). When verifier or
// stampValidator is nil the block stays unregistered (fixtures that only exercise unauthenticated
// surface pass nil).
//
// Gate: the route admits a caller holding the import permission of ANY kind (identity.users.import,
// purchase.suppliers.import, inventory.catalog.import, crm.customers.import, orders.customers.import); the handler then
// requires the permission of the kind asked for. Operators read a company's log inside its scope
// (X-Tenant-Id, the default: reads honoured) through the platform equivalents of those permissions
// (identity.users.import only; the workbook kinds are imported and read inside an impersonation
// session, ADR 0081). The inbox routes share the gate; each handler then needs the row's kind permission
// (another kind's row reads as 404 inbox_row_not_found). The retry route is served only when its
// landers are wired (a.Commands.RetryRow, cmd/api).
func AddRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, verifier authn.Verifier, stampValidator authn.StampValidator) {
	if verifier == nil || stampValidator == nil {
		return
	}
	p := permission.IdentityPermissions
	importsRead := authn.RequireAnyPermission(verifier, stampValidator,
		p.Users.Import, p.Purchase.Suppliers.Import, p.Inventory.Catalog.Import, p.Crm.Customers.Import, p.Orders.Customers.Import)

	mux.Handle("GET /api/v1/imports", importsRead(handleListImports(log, a)))
	mux.Handle("GET /api/v1/imports/{importId}", importsRead(handleGetImport(log, a)))
	mux.Handle("GET /api/v1/imports/inbox", importsRead(handleListInbox(log, a)))
	mux.Handle("GET /api/v1/imports/inbox/{rowId}", importsRead(handleGetInboxRow(log, a)))
	mux.Handle("POST /api/v1/imports/inbox/{rowId}/dismiss", importsRead(handleDismissInboxRow(log, a)))
	if a.Commands.RetryRow != nil {
		mux.Handle("POST /api/v1/imports/inbox/{rowId}/retry", importsRead(handleRetryInboxRow(log, a)))
	}
}

// handleListImports is GET /api/v1/imports?kind=&cursor=&page_size=: the company's imports of one
// kind, newest first.
func handleListImports(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		q := r.URL.Query()
		kind, ok := kindOf(w, r, q.Get("kind"))
		if !ok {
			return
		}
		cursor, err := pagination.Decode(q.Get("cursor"))
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidCursor, "invalid cursor")
			return
		}
		size, ok := httpanswer.PageSize(w, q.Get("page_size"))
		if !ok {
			return
		}
		page, err := a.Queries.ListImports.Handle(r.Context(), query.ListImportsQuery{
			TenantID: tenant.ID(effTenant), Kind: string(kind), Cursor: cursor, PageSize: size,
		})
		if err != nil {
			log.ErrorContext(r.Context(), "list imports failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		out := ListImportsResponse{Imports: make([]ImportLogEntryDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor}
		staff := callerIsStaff(r)
		for _, v := range page.Items {
			out.Imports = append(out.Imports, entryDto(v, staff))
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// kindOf reads the `kind` filter: required and one of the import kinds (400 invalid_filter), built
// already (400 import_kind_unavailable), and readable by the caller (403 forbidden).
func kindOf(w http.ResponseWriter, r *http.Request, raw string) (bulkimport.Kind, bool) {
	kind, known := bulkimport.ParseKind(raw)
	if !known {
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidFilter, "kind must be one of the import kinds")
		return "", false
	}
	perm, built := kindPermission[kind]
	if !built {
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeImportKindUnavailable, "")
		return "", false
	}
	if !authn.Satisfies(r.Context(), perm) {
		httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeForbidden, "")
		return "", false
	}
	return kind, true
}

// handleGetImport is GET /api/v1/imports/{importId}: one import of the company. Another company's
// import, and one of a kind the caller may not read, are both 404: neither is the caller's to see.
func handleGetImport(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
			return
		}
		id, ok := parseImportID(w, r)
		if !ok {
			return
		}
		v, err := a.Queries.GetImport.Handle(r.Context(), query.GetImportQuery{TenantID: tenant.ID(effTenant), ID: id})
		switch {
		case errors.Is(err, query.ErrNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeImportNotFound, "")
			return
		case err != nil:
			log.ErrorContext(r.Context(), "get import failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		if perm, built := kindPermission[bulkimport.Kind(v.Kind)]; !built || !authn.Satisfies(r.Context(), perm) {
			httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeImportNotFound, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, entryDto(v, callerIsStaff(r)))
	})
}

// parseImportID canonicalises {importId} (any spelling uuid.Parse accepts); else 400.
func parseImportID(w http.ResponseWriter, r *http.Request) (importlog.ID, bool) {
	id, ok := authn.CanonicalID(r.PathValue("importId"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidImportID, "importId must be a UUID")
		return "", false
	}
	return importlog.ID(id), true
}

// callerIsStaff reports whether the caller is a platform operator (LeadKart staff, not an
// impersonation session): only they are told which staff person ran an import.
func callerIsStaff(r *http.Request) bool {
	c, ok := authn.ClaimsFromContext(r.Context())
	return ok && authn.IsPlatformOperator(c)
}

// entryDto is the wire shape of one import. An import LeadKart staff ran reads by_support; the
// staff person is named to platform operators only (ADR 0076: never to the company).
func entryDto(v query.ImportView, staff bool) ImportLogEntryDto {
	d := ImportLogEntryDto{
		ID: v.ID, Kind: v.Kind, FileName: v.FileName, ActorMembershipID: v.ActorMembershipID, BySupport: v.OperatorPersonID != "",
		StartedAt: v.StartedAt, UpdatedAt: v.UpdatedAt, CreatedCount: v.CreatedCount, FailedCount: v.FailedCount, Status: string(v.Status),
	}
	if staff {
		d.OperatorPersonID = v.OperatorPersonID
	}
	return d
}
