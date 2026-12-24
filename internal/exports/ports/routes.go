// Package ports serves an export's status and file over HTTP (ADR 0094).
package ports

import (
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/exports/app"
)

// AddRoutes registers the exports routes on mux. Without a verifier and a stamp validator nothing is
// registered.
//
// Gate: any signed-in member; the handlers answer only the requester, and the file also re-checks the
// permissions of the export it was built by. An export is the caller's own company's (ADR 0092), so
// operator scope is refused.
func AddRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, verifier authn.Verifier, stampValidator authn.StampValidator) {
	if verifier == nil || stampValidator == nil {
		return
	}
	signedIn := authn.RequireFreshStamp(verifier, stampValidator)
	mux.Handle("GET /api/v1/exports/{id}", authn.RejectTenantScope(signedIn(handleGetExport(log, a))))
	mux.Handle("GET /api/v1/exports/{id}/file", authn.RejectTenantScope(signedIn(handleGetExportFile(log, a))))
}
