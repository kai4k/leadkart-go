package ports

import (
	"net/http"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/idempotency"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
)

// importRoutes registers the supplier import (workbook importer, ADR 0081):
//
//	POST /api/v1/purchase/suppliers/bulk   one chunk of the Suppliers sheet, row by row
//
// Gate: purchase.suppliers.import. LeadKart staff import through an impersonation session (preflight
// H1); under the operator's X-Tenant-Id scope the route is read only, as every Purchase write.
func (s server) importRoutes(mux *http.ServeMux, verifier authn.Verifier, validator authn.StampValidator) {
	imp := authn.RequirePermission(verifier, validator, permission.IdentityPermissions.Purchase.Suppliers.Import)
	mux.Handle("POST /api/v1/purchase/suppliers/bulk", imp(http.HandlerFunc(s.importSuppliers)))
}

// importSuppliers is POST /api/v1/purchase/suppliers/bulk: the per-row landing contract
// (bulkimport.DecodeLanding). A dry run may leave import_id out (Go mints it) and answers every row's
// state, writing nothing; a commit (with X-Command-Id) lands its created and incomplete suppliers and
// holds its to-fix rows in the Import inbox, and answers the same 200 {import_id, results}.
func (s server) importSuppliers(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	actor, ok := authn.ImportActor(r.Context())
	if !ok {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
		return
	}
	req, ok := bulkimport.DecodeLanding[command.ImportSupplierRow](w, r, ids.NewV7)
	if !ok {
		return
	}
	res, err := s.a.Commands.ImportSuppliers.Handle(r.Context(), command.ImportSuppliersCommand{
		TenantID: tenant.ID(tid), Actor: actor, Request: req, CommandID: commandIDOf(r)})
	if err != nil {
		if bulkimport.WriteError(w, err) {
			return
		}
		s.fail(w, r, err, "import suppliers")
		return
	}
	bulkimport.WriteLanded(w, res)
}

// commandIDOf is the request's X-Command-Id, or zero when it names none (refused on a commit by the
// command). The idempotency middleware has already refused a malformed one (400).
func commandIDOf(r *http.Request) uuid.UUID {
	id, err := uuid.Parse(r.Header.Get(idempotency.CommandIDHeader))
	if err != nil {
		return uuid.Nil
	}
	return id
}
