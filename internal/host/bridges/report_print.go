package bridges

import (
	"context"
	"errors"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
	documentsquery "github.com/leadkart/leadkart-go/internal/documents/app/query"
)

// ReportPrinter prints a report's file for the caller's company: the documents module
// prints the table on its letterhead and keeps nothing.
func ReportPrinter(render documentsquery.RenderUnarchivedHandler) func(context.Context, reportperiod.Printout) ([]byte, error) {
	return func(ctx context.Context, p reportperiod.Printout) ([]byte, error) {
		tenantID, _, ok := authn.ExportCaller(ctx)
		if !ok {
			return nil, errors.New("report print: no caller")
		}
		return render.Handle(ctx, documentsquery.RenderUnarchivedQuery{
			TenantID: tenantID, Template: "report", Day: p.To, Data: documentsquery.NewReportData(p),
		})
	}
}
