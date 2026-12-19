// Package ports holds the documents module's HTTP routes.
package ports

import (
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/documents/app"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// AddRoutes registers the documents routes on mux. When verifier or stampValidator is nil nothing is
// registered (fixtures that only exercise the unauthenticated surface pass nil).
//
// Gates: an image is uploaded under company_settings.manage and read under company_settings.read or
// .manage; the handlers then hold the permission of the image's own purpose (file.Purposes).
func AddRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, verifier authn.Verifier, stampValidator authn.StampValidator) {
	if verifier == nil || stampValidator == nil {
		return
	}
	p := permission.IdentityPermissions
	upload := authn.RequirePermission(verifier, stampValidator, p.CompanySettings.Manage)
	read := authn.RequireAnyPermission(verifier, stampValidator, p.CompanySettings.Read, p.CompanySettings.Manage)

	mux.Handle("POST /api/v1/files", upload(handleUploadFile(log, a)))
	mux.Handle("GET /api/v1/files/{fileId}", read(handleGetFile(log, a)))
	mux.Handle("GET /api/v1/files/{fileId}/contents", read(handleGetFileContent(log, a)))

	// Each kind is read under its own permission, which the handler holds; the gate admits the holders of any.
	printer := authn.RequireAnyPermission(verifier, stampValidator, p.Orders.Invoices.Read, p.Orders.Payments.Read,
		p.Orders.Cheques.Reconcile, p.Dispatch.ConsignmentNotes.Read, p.Purchase.Orders.Read, p.Purchase.Bills.Read,
		p.Purchase.JobWork.Read)
	mux.Handle("GET /api/v1/documents/{kindId}/{sourceId}", printer(handleGetDocument(log, a)))
	mux.Handle("POST /api/v1/documents/{kindId}/{sourceId}/share-links", printer(handleCreateShareLink(log, a)))
	mux.Handle("GET /api/v1/documents/{kindId}/{sourceId}/share-links", printer(handleListShareLinks(log, a)))
	mux.Handle("POST /api/v1/documents/{kindId}/{sourceId}/share-links/{linkId}/revocations", printer(handleRevokeShareLink(log, a)))
}
