package ports

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/app"
	"github.com/leadkart/leadkart-go/internal/people/domain/dailyreport"
)

const reportsExportRoute = "POST /api/v1/people/daily-reports/export"

func reportsExport(log *slog.Logger, a app.Application) tablehttp.ListExport[reportRow, reportsRequest] {
	p := permission.IdentityPermissions.People.Reports
	page := func(ctx context.Context, q reportsRequest) ([]reportRow, string, error) {
		page, err := a.Queries.Reports.List(ctx, q.ListReportsQuery)
		if err != nil {
			return nil, "", err
		}
		items := make([]reportRow, 0, len(page.Items))
		for _, s := range page.Items {
			items = append(items, reportRow{Snapshot: s, name: q.names[s.Member]})
		}
		if !page.HasMore {
			page.NextCursor = ""
		}
		return items, page.NextCursor, nil
	}
	return tablehttp.ListExport[reportRow, reportsRequest]{
		Route: reportsExportRoute, Name: "Daily reports", Stem: "daily-reports", Permissions: []string{p.Export},
		// a file built wider than the member's scope is now is not served
		IfHeld: []string{p.ReadAll, p.ReadTeam, p.Review},
		Spec:   dailyReportsSpec, Columns: reportExportColumns,
		Note: func(ctx context.Context, o tablehttp.Outcome) {
			authn.NoteExport(ctx, authn.ExportRecord{Format: string(o.Format), Rows: o.Rows, Params: o.Params})
		},
		Request: func(w http.ResponseWriter, r *http.Request) (reportsRequest, bool) {
			tid, ok := authn.EffectiveTenantID(r.Context())
			if !ok {
				httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeUnauthenticated, "")
				return reportsRequest{}, false
			}
			return reportsListRequest(w, r, log, a, tenancy.ID(tid))
		},
		// shortcut: counts by walking the list's pages, add a COUNT query if report files grow large
		Count: func(ctx context.Context, q reportsRequest, limit int) (int, error) {
			n := 0
			q.PageSize = tablehttp.ExportPageSize
			for n < limit {
				got, err := a.Queries.Reports.List(ctx, q.ListReportsQuery)
				if err != nil {
					return 0, err
				}
				n += len(got.Items)
				if !got.HasMore {
					break
				}
				binding := pagination.BindTenant(pagination.ListPeopleDailyReports, q.TenantID)
				if q.Cursor, err = pagination.DecodeFor(got.NextCursor, binding, q.Sort, q.kind); err != nil {
					return 0, err
				}
			}
			return min(n, limit), nil
		},
		Page: page,
		Offset: func(context.Context) (int, error) {
			// the market's civil time, as the module's own business day
			return commercepolicy.Default().Expiry.BusinessDayUTCOffsetMinutes, nil
		},
	}
}

var reportStateLabels = map[dailyreport.State]string{
	dailyreport.Draft: "Draft", dailyreport.Submitted: "Submitted",
	dailyreport.Approved: "Approved", dailyreport.Returned: "Returned",
}

// reportRow is one report and its member's name.
type reportRow struct {
	dailyreport.Snapshot
	name string
}

func reportExportColumns(offsetMinutes int) []tablehttp.Column[reportRow] {
	col := func(key, label string, kind tablehttp.Kind, priority int, value func(reportRow) tablehttp.Cell) tablehttp.Column[reportRow] {
		return tablehttp.Column[reportRow]{
			ColumnMeta: tablehttp.ColumnMeta{Key: key, Label: label, Kind: kind, Priority: priority}, Value: value,
		}
	}
	// a report holds no figures until it is submitted
	count := func(key, label string, kind tablehttp.Kind, of func(dailyreport.Counts) int64) tablehttp.Column[reportRow] {
		return col(key, label, kind, 3, func(v reportRow) tablehttp.Cell {
			switch {
			case v.Counts == nil:
				return tablehttp.Empty(kind)
			case kind == tablehttp.KindMoney:
				return tablehttp.Money(of(*v.Counts))
			}
			return tablehttp.Quantity(of(*v.Counts))
		})
	}
	text := func(key, label string, priority int, of func(reportRow) string) tablehttp.Column[reportRow] {
		return col(key, label, tablehttp.KindText, priority, func(v reportRow) tablehttp.Cell { return tablehttp.Text(of(v)) })
	}
	return []tablehttp.Column[reportRow]{
		text("member", "Member", 1, func(v reportRow) string { return v.name }),
		col("date", "Date", tablehttp.KindDate, 1, func(v reportRow) tablehttp.Cell { return tablehttp.Date(v.BusinessDate) }),
		text("state", "Status", 1, func(v reportRow) string { return reportStateLabels[v.State] }),
		col("submitted_at", "Submitted on", tablehttp.KindDate, 2, func(v reportRow) tablehttp.Cell {
			if v.SubmittedAt.IsZero() {
				return tablehttp.Empty(tablehttp.KindDate)
			}
			return tablehttp.Date(expiry.BusinessDay(v.SubmittedAt, offsetMinutes))
		}),
		count("calls", "Calls", tablehttp.KindQuantity, func(c dailyreport.Counts) int64 { return c.Calls }),
		count("connected", "Connected", tablehttp.KindQuantity, func(c dailyreport.Counts) int64 { return c.CallsConnected }),
		count("follow_ups_due", "Follow-ups due", tablehttp.KindQuantity, func(c dailyreport.Counts) int64 { return c.FollowUpsDue }),
		count("follow_ups_on_time", "Follow-ups on time", tablehttp.KindQuantity, func(c dailyreport.Counts) int64 { return c.FollowUpsOnTime }),
		count("quotations", "Quotations", tablehttp.KindQuantity, func(c dailyreport.Counts) int64 { return c.Quotations }),
		count("orders", "Orders", tablehttp.KindQuantity, func(c dailyreport.Counts) int64 { return c.Orders }),
		count("orders_value", "Orders value", tablehttp.KindMoney, func(c dailyreport.Counts) int64 { return c.OrdersPaise }),
		count("collected", "Collected", tablehttp.KindMoney, func(c dailyreport.Counts) int64 { return c.CollectedPaise }),
		count("tasks_completed", "Tasks completed", tablehttp.KindQuantity, func(c dailyreport.Counts) int64 { return c.TasksCompleted }),
		text("notes", "Notes", 2, func(v reportRow) string { return v.Notes }),
		text("plan", "Plan", 3, func(v reportRow) string { return v.Plan }),
	}
}

// ExportBuilders are the builders of the People lists' files, for the export job and the download.
func ExportBuilders(exporter *tablehttp.Exporter, a app.Application, log *slog.Logger) []tablehttp.Builder {
	return []tablehttp.Builder{reportsExport(log, a).Builder(exporter)}
}

// addExportRoutes registers the lists' export routes; the list's own scope narrows the rows.
func addExportRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, verifier authn.Verifier, stampValidator authn.StampValidator, exporter *tablehttp.Exporter, requests tablehttp.Requester) {
	p := permission.IdentityPermissions.People.Reports
	export := authn.RequirePermission(verifier, stampValidator, p.Export)
	mux.Handle("POST /api/v1/people/daily-reports/export",
		authn.RejectTenantScope(export(reportsExport(log, a).Handler(exporter, requests))))
}
