package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/purchase/app"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
)

// payablesExportRoute asks for the payables list's file (ADR 0094).
const payablesExportRoute = "POST /api/v1/purchase/payables/export"

// payablesExport is the payables list's export: the list's own request and query handler.
func payablesExport(s server) tablehttp.ListExport[query.PayableRow, query.ListPayablesQuery] {
	p := permission.IdentityPermissions.Purchase.Payments
	return tablehttp.ListExport[query.PayableRow, query.ListPayablesQuery]{
		Route: payablesExportRoute, Name: "Payables", Stem: "payables", Permissions: []string{p.Export, p.Read},
		Spec: payablesSpec, Totals: true, Columns: payableExportColumns,
		Note: func(ctx context.Context, o tablehttp.Outcome) {
			authn.NoteExport(ctx, authn.ExportRecord{Format: string(o.Format), Rows: o.Rows, Params: o.Params})
		},
		Request: s.payablesRequest,
		Count: func(ctx context.Context, q query.ListPayablesQuery, limit int) (int, error) {
			return s.a.Queries.ListPayables.Count(ctx, q, limit)
		},
		Refusal: func(err error) error {
			switch {
			case errors.Is(err, query.ErrInvalidMissingFilter):
				return &tablehttp.Refusal{Status: http.StatusBadRequest, Code: errCodeInvalidMissingFilter, Message: "missing must be bill_number"}
			case errors.Is(err, query.ErrInvalidFilter):
				return &tablehttp.Refusal{Status: http.StatusBadRequest, Code: errCodeInvalidFilter, Message: "bucket must be an ageing bucket"}
			}
			return err
		},
		Offset: func(context.Context) (int, error) { return company.BusinessDayOffsetMinutes(), nil },
		Page: func(ctx context.Context, q query.ListPayablesQuery) ([]query.PayableRow, string, error) {
			page, err := s.a.Queries.ListPayables.Handle(ctx, q)
			if !page.HasMore {
				page.NextCursor = ""
			}
			return page.Items, page.NextCursor, err
		},
	}
}

// addExportRoutes registers the payables export: the list's read permission and its export one.
func addExportRoutes(mux *http.ServeMux, s server, verifier authn.Verifier, stampValidator authn.StampValidator, exporter *tablehttp.Exporter, requests tablehttp.Requester) {
	p := permission.IdentityPermissions.Purchase.Payments
	mux.Handle("POST /api/v1/purchase/payables/export", authn.RejectTenantScope(
		authn.RequirePermission(verifier, stampValidator, p.Read)(authn.RequirePermission(verifier, stampValidator, p.Export)(
			payablesExport(s).Handler(exporter, requests)))))
}

// ExportBuilders are the builders of the purchase lists' files, for the export job and the download.
func ExportBuilders(exporter *tablehttp.Exporter, a app.Application, log *slog.Logger) []tablehttp.Builder {
	return []tablehttp.Builder{payablesExport(server{log: log, a: a}).Builder(exporter)}
}
