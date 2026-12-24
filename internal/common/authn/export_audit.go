package authn

import (
	"cmp"
	"context"
	"net/http"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// exportSuffix ends every route that answers a file or asks for one (ADR 0092, ADR 0094).
const exportSuffix = "/export"

// exportFileRoute serves the file the export job built; fileSuffix is its path's ending.
const (
	exportFileRoute = "GET /api/v1/exports/{id}/file"
	exportsPrefix   = "/api/v1/exports/"
	fileSuffix      = "/file"
)

// ExportRecord is what a [WriteRecord] of an export route says about the file.
type ExportRecord struct {
	// Format is "csv", "xlsx" or "json"; "" when the request named no format the API writes.
	Format string
	// Rows is how many rows left the server.
	Rows int
	// Params are the filters the file was asked with, as tablehttp.AuditParams keeps them: never a
	// free-text search.
	Params map[string]string
	// Aborted is true for a file cut short after its headers left.
	Aborted bool
	// Route is the POST route that asked for a downloaded file.
	Route string
}

// IsExportRoute reports whether the route registered as pattern is an export: a GET or POST whose
// pattern ends /export, or the built file's download. Such a route is audited as an export (ADR 0092,
// ADR 0094): [AuditWrites] records every request to it and an impersonation token is refused on it.
func IsExportRoute(pattern string) bool {
	if pattern == exportFileRoute {
		return true
	}
	method, path, _ := strings.Cut(pattern, " ")
	return (method == http.MethodGet || method == http.MethodPost) && strings.HasSuffix(path, exportSuffix)
}

// mayBeExport is the cheap test a read passes before it is wrapped for the audit: only the routed
// pattern decides ([IsExportRoute]), and no export route serves a path without one of these shapes.
func mayBeExport(r *http.Request) bool {
	p := r.URL.Path
	return strings.HasSuffix(p, exportSuffix) || strings.HasPrefix(p, exportsPrefix) && strings.HasSuffix(p, fileSuffix)
}

// NoteExport tells the request's audit how its export ended; an export route's tablehttp.Note passes its
// outcome through (tablehttp is ports-only, so the record is plain values). Outside an audited export it
// does nothing.
func NoteExport(ctx context.Context, rec ExportRecord) {
	wa, ok := ctx.Value(writeAuditKey{}).(*writeAudit)
	if !ok {
		return
	}
	wa.export = &rec
}

// ExportCaller is the tablehttp.Caller of every export route: the tenant the request reads (the platform
// tenant for a platform caller) and the member who asks, whose concurrent exports the exporter caps.
func ExportCaller(ctx context.Context) (tenantID tenancy.ID, memberID string, ok bool) {
	claims, ok := ClaimsFromContext(ctx)
	if !ok {
		return "", "", false
	}
	memberID = cmp.Or(claims.MembershipID, claims.Subject)
	if id, found := EffectiveTenantID(ctx); found {
		tenantID = tenancy.ID(id)
	}
	return tenantID, memberID, memberID != ""
}

// askedExport is what is known of an export the handler never ran: the format its query names, kept
// only when it is one the API writes. nil when there is none.
func askedExport(r *http.Request) *ExportRecord {
	switch f := r.URL.Query().Get("format"); f {
	case "csv", "xlsx", "json": // tablehttp.Format's values; ports-only tablehttp is not imported here
		return &ExportRecord{Format: f}
	}
	return nil
}
