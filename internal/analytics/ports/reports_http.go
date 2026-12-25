// reports_http.go — the activity and lead-return reports (PBI-36).

package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/analytics/app"
	"github.com/leadkart/leadkart-go/internal/analytics/app/query"
	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

const (
	complianceRoute  = "GET /api/v1/analytics/reports/follow-up-compliances"
	repActivityRoute = "GET /api/v1/analytics/reports/rep-activities"
	leadSourceRoute  = "GET /api/v1/analytics/reports/lead-source-rois"
	marketplaceRoute = "GET /api/v1/analytics/reports/marketplace-rois"

	complianceExportRoute  = "POST /api/v1/analytics/reports/follow-up-compliances/export"
	repActivityExportRoute = "POST /api/v1/analytics/reports/rep-activities/export"
	leadSourceExportRoute  = "POST /api/v1/analytics/reports/lead-source-rois/export"
	marketplaceExportRoute = "POST /api/v1/analytics/reports/marketplace-rois/export"
)

func column[T any](key, label string, kind tablehttp.Kind, priority int, total bool, value func(T) tablehttp.Cell) tablehttp.Column[T] { // arch-test:bare-any-generic — one column builder for the module's row types.
	return tablehttp.Column[T]{ColumnMeta: tablehttp.ColumnMeta{Key: key, Label: label, Kind: kind, Priority: priority, Total: total}, Value: value}
}

func rateCell(part, whole int64) tablehttp.Cell {
	if whole == 0 {
		return tablehttp.Empty(tablehttp.KindRate)
	}
	return tablehttp.Rate(int(part * 10_000 / whole))
}

func complianceColumns(int) []tablehttp.Column[query.Scorecard] {
	type row = query.Scorecard
	count := func(key, label string, priority int, value func(row) int64) tablehttp.Column[row] {
		return column(key, label, tablehttp.KindQuantity, priority, true, func(v row) tablehttp.Cell { return tablehttp.Quantity(value(v)) })
	}
	return []tablehttp.Column[row]{
		column("member", "Member", tablehttp.KindText, 1, false, func(v row) tablehttp.Cell { return tablehttp.Text(v.Name) }),
		count("followups_due", "Due", 1, func(v row) int64 { return v.Own.FollowupsDue }),
		count("followups_on_time", "On time", 1, func(v row) int64 { return v.Own.FollowupsOnTime }),
		count("followups_late", "Late", 2, func(v row) int64 { return v.Own.FollowupsLate }),
		count("followups_missed", "Missed", 1, func(v row) int64 { return v.Own.FollowupsMissed }),
		column("on_time_bps", "On time %", tablehttp.KindRate, 1, false, func(v row) tablehttp.Cell {
			return rateCell(v.Own.FollowupsOnTime, v.Own.FollowupsDue)
		}),
	}
}

func repActivityColumns(int) []tablehttp.Column[query.Scorecard] {
	type row = query.Scorecard
	count := func(key, label string, kind tablehttp.Kind, priority int, value func(row) int64) tablehttp.Column[row] {
		return column(key, label, kind, priority, true, func(v row) tablehttp.Cell {
			if kind == tablehttp.KindMoney {
				return tablehttp.Money(value(v))
			}
			return tablehttp.Quantity(value(v))
		})
	}
	n, money := tablehttp.KindQuantity, tablehttp.KindMoney
	return []tablehttp.Column[row]{
		column("member", "Member", tablehttp.KindText, 1, false, func(v row) tablehttp.Cell { return tablehttp.Text(v.Name) }),
		count("calls", "Calls", n, 1, func(v row) int64 { return v.Own.Calls }),
		count("connected", "Connected", n, 2, func(v row) int64 { return v.Own.CallsConnected }),
		count("leads_touched", "Leads touched", n, 2, func(v row) int64 { return v.Own.LeadsTouched }),
		count("leads_converted", "Converted", n, 1, func(v row) int64 { return v.Own.Conversions }),
		count("followups_due", "Follow-ups due", n, 3, func(v row) int64 { return v.Own.FollowupsDue }),
		count("followups_on_time", "Follow-ups on time", n, 3, func(v row) int64 { return v.Own.FollowupsOnTime }),
		count("followups_late", "Follow-ups late", n, 3, func(v row) int64 { return v.Own.FollowupsLate }),
		count("followups_missed", "Follow-ups missed", n, 3, func(v row) int64 { return v.Own.FollowupsMissed }),
		count("quotations", "Quotations", n, 2, func(v row) int64 { return v.Own.Quotations }),
		count("orders", "Orders", n, 1, func(v row) int64 { return v.Own.Orders }),
		count("orders_paise", "Order value", money, 2, func(v row) int64 { return v.Own.OrdersPaise }),
		count("invoiced_paise", "Invoiced", money, 3, func(v row) int64 { return v.Own.InvoicedPaise }),
		count("credited_paise", "Credited", money, 3, func(v row) int64 { return v.Own.CreditedPaise }),
		count("net_invoiced_paise", "Net invoiced", money, 1, func(v row) int64 { return query.NetInvoicedPaise(v.Own) }),
		count("collected_paise", "Collected", money, 1, func(v row) int64 { return v.Own.CollectionsPaise }),
		count("new_customers", "New customers", n, 2, func(v row) int64 { return v.Own.NewCustomers }),
		count("tasks_completed", "Tasks done", n, 3, func(v row) int64 { return v.Own.TasksCompleted }),
	}
}

// roiColumns are the figures of either return report, after the columns naming the group.
func roiColumns[T any](figures func(T) query.ROIFigures, leads, spend string) []tablehttp.Column[T] { // arch-test:bare-any-generic — the two report rows share their figures.
	return []tablehttp.Column[T]{
		column("leads", leads, tablehttp.KindQuantity, 1, true, func(v T) tablehttp.Cell { return tablehttp.Quantity(figures(v).Leads) }),
		column("converted", "Converted", tablehttp.KindQuantity, 1, true, func(v T) tablehttp.Cell { return tablehttp.Quantity(figures(v).Converted) }),
		column("conversion_bps", "Conversion %", tablehttp.KindRate, 1, false, func(v T) tablehttp.Cell { return rateCell(figures(v).Converted, figures(v).Leads) }),
		column("revenue_paise", "Revenue", tablehttp.KindMoney, 1, true, func(v T) tablehttp.Cell { return tablehttp.Money(figures(v).RevenuePaise) }),
		column("spend_paise", spend, tablehttp.KindMoney, 2, true, func(v T) tablehttp.Cell { return tablehttp.Money(figures(v).SpendPaise) }),
		column("revenue_per_lead_paise", "Revenue per lead", tablehttp.KindMoney, 3, false, func(v T) tablehttp.Cell {
			if f := figures(v); f.Leads > 0 {
				return tablehttp.Money(f.RevenuePaise / f.Leads)
			}
			return tablehttp.Empty(tablehttp.KindMoney)
		}),
	}
}

func leadSourceColumns(int) []tablehttp.Column[query.LeadSourceRow] {
	return append([]tablehttp.Column[query.LeadSourceRow]{
		column("source", "Source", tablehttp.KindText, 1, false, func(v query.LeadSourceRow) tablehttp.Cell { return tablehttp.Text(v.Source) }),
	}, roiColumns(func(v query.LeadSourceRow) query.ROIFigures { return v.ROIFigures }, "Leads", "Spend")...)
}

func marketplaceColumns(int) []tablehttp.Column[query.MarketplaceRow] {
	type row = query.MarketplaceRow
	return append([]tablehttp.Column[row]{
		column("month", "Month", tablehttp.KindText, 1, false, func(v row) tablehttp.Cell { return tablehttp.Text(v.Month.Format(monthLayout)) }),
		column("tier", "Tier", tablehttp.KindText, 1, false, func(v row) tablehttp.Cell { return tablehttp.Text(v.Tier) }),
	}, roiColumns(func(v row) query.ROIFigures { return v.ROIFigures }, "Bought", "Paid")...)
}

// scopedReport is what the four reports share: the route's export half, cut to the caller's scope.
func scopedReport[T, Q any]( // arch-test:bare-any-generic — the reports differ only in row and query.
	log *slog.Logger, a app.Application, list tablehttp.ListExport[T, Q],
) tablehttp.Report[T, Q] {
	p := permission.IdentityPermissions
	// cut to the caller's scope, so a file built wider is not served after it shrinks
	list.IfHeld = []string{p.Meta.TenantAdmin, p.Reports.Performance.View, p.Reports.Performance.ViewTeam}
	list.Note = func(ctx context.Context, o tablehttp.Outcome) {
		authn.NoteExport(ctx, authn.ExportRecord{Format: string(o.Format), Rows: o.Rows, Params: o.Params})
	}
	list.Offset = func(ctx context.Context) (int, error) {
		tid, _, ok := authn.ExportCaller(ctx)
		if !ok {
			return 0, errors.New("the ask has no caller")
		}
		return a.BusinessDay(ctx, tid)
	}
	return tablehttp.Report[T, Q]{
		ListExport: list,
		Fail: func(w http.ResponseWriter, r *http.Request, err error) {
			if errors.Is(err, query.ErrMemberNotFound) {
				httpanswer.WriteProblem(w, http.StatusNotFound, errCodeMemberNotFound, "no such member among those you may read")
				return
			}
			log.ErrorContext(r.Context(), "analytics report", slog.String("report", list.Stem), slog.Any("error", err))
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternal, "")
		},
	}
}

// reportAsk is what every report request reads: the tenant, the period, the caller's scope and one
// optional member named by param.
func reportAsk(log *slog.Logger, a app.Application, w http.ResponseWriter, r *http.Request, param string) (ask query.GetScorecardsQuery, ok bool) {
	tid, ok := tenancy.FromContext(r.Context())
	if !ok {
		httpanswer.WriteProblem(w, http.StatusForbidden, errCodeUnauthenticated, "")
		return ask, false
	}
	period, refusal := tablehttp.ParsePeriod(r.URL.Query())
	if refusal != nil {
		refusal.Write(w)
		return ask, false
	}
	member := ""
	if raw := r.URL.Query().Get(param); raw != "" {
		if member, ok = authn.CanonicalID(raw); !ok {
			httpanswer.WriteFieldErrors(w, http.StatusBadRequest, errCodeInvalidFilter, map[string][]string{param: {"not_allowed"}})
			return ask, false
		}
	}
	scope, caller, err := performanceScope(r.Context(), a)
	if err != nil {
		internal(w, log, r, "report: scope", err)
		return ask, false
	}
	return query.GetScorecardsQuery{TenantID: tid, CallerID: caller, Scope: scope, Root: member, Period: period}, true
}

func scorecardReport(log *slog.Logger, a app.Application, list tablehttp.ListExport[query.Scorecard, query.GetScorecardsQuery]) tablehttp.Report[query.Scorecard, query.GetScorecardsQuery] {
	type row = query.Scorecard
	list.Permissions = []string{permission.IdentityPermissions.Reports.Performance.Export}
	list.Request = func(w http.ResponseWriter, r *http.Request) (query.GetScorecardsQuery, bool) {
		return reportAsk(log, a, w, r, "root")
	}
	report := scopedReport(log, a, list)
	report.Ref = func(v row) *tablehttp.Ref { return &tablehttp.Ref{Kind: "member", ID: v.MembershipID} }
	report.Dimensions = []tablehttp.Dimension[row]{{Key: "team", Label: "Team", IDName: "membership_id", Value: func(v row) (string, string) {
		// a manager outside the scope is not named
		if v.ManagerName == "" {
			return "", ""
		}
		return v.ReportsTo, v.ManagerName
	}}}
	return report.Whole(func(ctx context.Context, q query.GetScorecardsQuery, _ int) ([]row, error) {
		got, err := a.Queries.GetScorecards.Handle(ctx, q)
		return got.Nodes, err
	})
}

func complianceReport(log *slog.Logger, a app.Application) tablehttp.Report[query.Scorecard, query.GetScorecardsQuery] {
	return scorecardReport(log, a, tablehttp.ListExport[query.Scorecard, query.GetScorecardsQuery]{
		Route: complianceExportRoute, Name: "Follow-up compliance", Stem: "follow-up-compliances",
		Spec: complianceSpec, Columns: complianceColumns,
	})
}

func repActivityReport(log *slog.Logger, a app.Application) tablehttp.Report[query.Scorecard, query.GetScorecardsQuery] {
	return scorecardReport(log, a, tablehttp.ListExport[query.Scorecard, query.GetScorecardsQuery]{
		Route: repActivityExportRoute, Name: "Rep activity", Stem: "rep-activities",
		Spec: repActivitySpec, Columns: repActivityColumns,
	})
}

func leadSourceReport(log *slog.Logger, a app.Application) tablehttp.Report[query.LeadSourceRow, query.GetLeadSourceROIQuery] {
	return scopedReport(log, a, tablehttp.ListExport[query.LeadSourceRow, query.GetLeadSourceROIQuery]{
		Route: leadSourceExportRoute, Name: "Lead source ROI", Stem: "lead-source-rois",
		Permissions: []string{permission.IdentityPermissions.Reports.Performance.Export, permission.IdentityPermissions.Reports.Performance.ViewTeam},
		Spec:        leadSourceSpec, Columns: leadSourceColumns,
		Request: func(w http.ResponseWriter, r *http.Request) (query.GetLeadSourceROIQuery, bool) {
			ask, ok := reportAsk(log, a, w, r, "member")
			return query.GetLeadSourceROIQuery{TenantID: ask.TenantID, Scope: ask.Scope, Member: ask.Root, Period: ask.Period}, ok
		},
	}).Whole(func(ctx context.Context, q query.GetLeadSourceROIQuery, _ int) ([]query.LeadSourceRow, error) {
		return a.Queries.LeadSourceROI.Handle(ctx, q)
	})
}

func marketplaceReport(log *slog.Logger, a app.Application) tablehttp.Report[query.MarketplaceRow, query.GetMarketplaceROIQuery] {
	type row = query.MarketplaceRow
	p := permission.IdentityPermissions.Reports.Marketplace
	report := scopedReport(log, a, tablehttp.ListExport[row, query.GetMarketplaceROIQuery]{
		Route: marketplaceExportRoute, Name: "Marketplace ROI", Stem: "marketplace-rois",
		Permissions: []string{p.Export, p.View},
		Spec:        marketplaceSpec, Columns: marketplaceColumns, TextParams: []string{"tier"},
		Request: func(w http.ResponseWriter, r *http.Request) (query.GetMarketplaceROIQuery, bool) {
			ask, ok := reportAsk(log, a, w, r, "")
			return query.GetMarketplaceROIQuery{TenantID: ask.TenantID, Scope: ask.Scope, Tier: r.URL.Query().Get("tier"), Period: ask.Period}, ok
		},
	})
	report.Dimensions = []tablehttp.Dimension[row]{
		{Key: "tier", Label: "Tier", Value: func(v row) (string, string) { return v.Tier, v.Tier }},
		{Key: "month", Label: "Month", Value: func(v row) (string, string) { m := v.Month.Format(monthLayout); return m, m }},
	}
	return report.Whole(func(ctx context.Context, q query.GetMarketplaceROIQuery, _ int) ([]row, error) {
		return a.Queries.MarketplaceROI.Handle(ctx, q)
	})
}

// ExportBuilders are the analytics files the exports job builds.
func ExportBuilders(exporter *tablehttp.Exporter, a app.Application, log *slog.Logger) []tablehttp.Builder {
	return []tablehttp.Builder{
		complianceReport(log, a).Builder(exporter), repActivityReport(log, a).Builder(exporter),
		leadSourceReport(log, a).Builder(exporter), marketplaceReport(log, a).Builder(exporter),
	}
}
