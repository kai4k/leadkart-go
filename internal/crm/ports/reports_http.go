// reports_http.go — the funnel, lost reasons, lead ageing and calls-by-hour reports, and the
// company's call list (PBI-35).

package ports

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/gststate"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/calllog"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

const (
	funnelExportRoute      = "POST /api/v1/crm/reports/funnels/export"
	lostReasonsExportRoute = "POST /api/v1/crm/reports/lost-reasons/export"
	leadAgeingExportRoute  = "POST /api/v1/crm/reports/lead-ageings/export"
	callsByHourExportRoute = "POST /api/v1/crm/reports/hourly-calls/export"
)

// reportAsk reads what every CRM report asks with: the caller's tenant and lead scope and the URL.
// ok false means the answer is already written.
func reportAsk(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application) (tid tenancy.ID, scope leadScope, q url.Values, ok bool) {
	tid, ok = tenancy.FromContext(r.Context())
	if !ok {
		httpanswer.WriteProblem(w, http.StatusForbidden, errCodeForbidden, "")
		return "", leadScope{}, nil, false
	}
	s, err := resolveScope(r.Context(), a)
	if err != nil {
		log.ErrorContext(r.Context(), "crm: report scope", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
		return "", leadScope{}, nil, false
	}
	return tid, leadScope{s}, r.URL.Query(), true
}

// refuseReport answers a filter refusal.
func refuseReport(w http.ResponseWriter, log *slog.Logger, r *http.Request, err error) {
	if !httpanswer.ListQueryProblem(w, err) {
		log.ErrorContext(r.Context(), "crm: report query", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
	}
}

func isMemberID(s string) bool {
	_, ok := authn.CanonicalID(s)
	return ok
}

// leadFilter reads the lead filters a report's spec offers; a filter the spec lacks is not read.
func leadFilter(spec *listquery.ListSpec, q url.Values) (query.ReportLeadFilter, error) {
	var f query.ReportLeadFilter
	var err error
	offers := func(key string) bool { return q.Has(key) && slices.Contains(spec.Filters, key) }
	if offers("rep") {
		if f.Reps, err = spec.Multi(q, "rep", isMemberID); err != nil {
			return f, err
		}
	}
	for _, one := range []struct {
		key   string
		into  *string
		valid func(string) bool
	}{
		{"source", &f.Source, func(s string) bool { _, e := crmlead.ParseSource(s); return e == nil }},
		{"stage", &f.Stage, func(s string) bool { _, e := crmlead.ParseStage(s); return e == nil }},
		{"temperature", &f.Temperature, func(s string) bool { _, e := crmlead.ParseTemperature(s); return e == nil }},
		{"state", &f.StateCode, gststate.IsCurrentCode},
	} {
		if !offers(one.key) {
			continue
		}
		if *one.into, err = oneValue(spec, q, one.key, one.valid); err != nil {
			return f, err
		}
	}
	return f, nil
}

func reportColumn[T any](key, label string, kind tablehttp.Kind, priority int, value func(T) tablehttp.Cell) tablehttp.Column[T] { // arch-test:bare-any-generic — a column over any row.
	return tablehttp.Column[T]{ColumnMeta: tablehttp.ColumnMeta{Key: key, Label: label, Kind: kind, Priority: priority}, Value: value}
}

func totalled[T any](c tablehttp.Column[T]) tablehttp.Column[T] { // arch-test:bare-any-generic — marks any column.
	c.Total = true
	return c
}

func optionalQuantity(n *int64) tablehttp.Cell {
	if n == nil {
		return tablehttp.Empty(tablehttp.KindQuantity)
	}
	return tablehttp.Quantity(*n)
}

func funnelColumns(int) []tablehttp.Column[query.FunnelRow] {
	type row = query.FunnelRow
	return []tablehttp.Column[row]{
		reportColumn("stage", "Stage", tablehttp.KindText, 1, func(v row) tablehttp.Cell { return tablehttp.Text(v.Stage) }),
		reportColumn("reached", "Reached", tablehttp.KindQuantity, 1, func(v row) tablehttp.Cell { return tablehttp.Quantity(v.Reached) }),
		reportColumn("to_next_bps", "To next stage", tablehttp.KindRate, 1, func(v row) tablehttp.Cell {
			if v.ToNextBps == nil {
				return tablehttp.Empty(tablehttp.KindRate)
			}
			return tablehttp.Rate(int(*v.ToNextBps))
		}),
		reportColumn("median_days_to_next", "Median days to next", tablehttp.KindQuantity, 2, func(v row) tablehttp.Cell { return optionalQuantity(v.MedianDaysToNext) }),
		totalled(reportColumn("lost_here", "Lost at this stage", tablehttp.KindQuantity, 2, func(v row) tablehttp.Cell { return tablehttp.Quantity(v.LostHere) })),
	}
}

func lostReasonColumns(int) []tablehttp.Column[query.LostReasonRow] {
	type row = query.LostReasonRow
	return []tablehttp.Column[row]{
		reportColumn("reason", "Reason", tablehttp.KindText, 1, func(v row) tablehttp.Cell {
			if v.Reason == "" {
				return tablehttp.Text("No reason given")
			}
			return tablehttp.Text(v.Reason)
		}),
		totalled(reportColumn("leads", "Leads", tablehttp.KindQuantity, 1, func(v row) tablehttp.Cell { return tablehttp.Quantity(v.Leads) })),
		reportColumn("share_bps", "Share", tablehttp.KindRate, 2, func(v row) tablehttp.Cell { return tablehttp.Rate(int(v.ShareBps)) }),
		reportColumn("median_days_to_lose", "Median days to lose", tablehttp.KindQuantity, 2, func(v row) tablehttp.Cell { return optionalQuantity(v.MedianDaysToLose) }),
	}
}

func leadAgeingColumns(int) []tablehttp.Column[query.LeadAgeingRow] {
	type row = query.LeadAgeingRow
	return []tablehttp.Column[row]{
		reportColumn("bucket", "Age", tablehttp.KindText, 1, func(v row) tablehttp.Cell { return tablehttp.Text(v.Bucket) }),
		totalled(reportColumn("open_leads", "Open leads", tablehttp.KindQuantity, 1, func(v row) tablehttp.Cell { return tablehttp.Quantity(v.Open) })),
		totalled(reportColumn("hot", "Hot", tablehttp.KindQuantity, 2, func(v row) tablehttp.Cell { return tablehttp.Quantity(v.Hot) })),
		totalled(reportColumn("never_called", "Never called", tablehttp.KindQuantity, 2, func(v row) tablehttp.Cell { return tablehttp.Quantity(v.NeverCalled) })),
	}
}

func callsByHourColumns(int) []tablehttp.Column[query.CallHourRow] {
	type row = query.CallHourRow
	return []tablehttp.Column[row]{
		reportColumn("weekday", "Weekday", tablehttp.KindText, 1, func(v row) tablehttp.Cell { return tablehttp.Text(time.Weekday(v.Weekday % 7).String()) }),
		reportColumn("hour", "Hour", tablehttp.KindQuantity, 1, func(v row) tablehttp.Cell { return tablehttp.Quantity(int64(v.Hour)) }),
		totalled(reportColumn("calls", "Calls", tablehttp.KindQuantity, 1, func(v row) tablehttp.Cell { return tablehttp.Quantity(v.Calls) })),
		totalled(reportColumn("connected", "Connected", tablehttp.KindQuantity, 2, func(v row) tablehttp.Cell { return tablehttp.Quantity(v.Connected) })),
		reportColumn("connected_bps", "Connect rate", tablehttp.KindRate, 2, func(v row) tablehttp.Cell { return tablehttp.Rate(int(v.ConnectedBps)) }),
	}
}

// crmExport is the part of a CRM report's export that is the same for all of them.
func crmExport[T, Q any](a app.Application, route, name, stem string, spec *listquery.ListSpec, columns func(int) []tablehttp.Column[T], request func(http.ResponseWriter, *http.Request) (Q, bool)) tablehttp.ListExport[T, Q] { // arch-test:bare-any-generic — any report row and query.
	p := permission.IdentityPermissions.Reports.CRM
	leads := permission.IdentityPermissions.Crm.Leads
	return tablehttp.ListExport[T, Q]{
		Route: route, Name: name, Stem: stem,
		Permissions: []string{p.Export, p.View, leads.Read},
		// every CRM report is cut to the lead scope, so a file built wider is not served after it shrinks
		IfHeld: []string{leads.ReadAll, leads.ReadTeam, leads.ReadUnassigned},
		Spec:   spec, Columns: columns, Request: request,
		Note: func(ctx context.Context, o tablehttp.Outcome) {
			authn.NoteExport(ctx, authn.ExportRecord{Format: string(o.Format), Rows: o.Rows, Params: o.Params})
		},
		Offset: func(ctx context.Context) (int, error) {
			tid, _, ok := authn.ExportCaller(ctx)
			if !ok {
				return 0, errors.New("the ask has no caller")
			}
			return a.Queries.ListLeads.CompanyOffsetMinutes(ctx, tid)
		},
	}
}

func reportFail(log *slog.Logger, name string) func(http.ResponseWriter, *http.Request, error) {
	return func(w http.ResponseWriter, r *http.Request, err error) {
		log.ErrorContext(r.Context(), name, slog.Any("error", err))
		httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
	}
}

func funnelReport(log *slog.Logger, a app.Application) tablehttp.Report[query.FunnelRow, query.FunnelQuery] {
	request := func(w http.ResponseWriter, r *http.Request) (query.FunnelQuery, bool) {
		var none query.FunnelQuery
		tid, scope, q, ok := reportAsk(w, r, log, a)
		if !ok {
			return none, false
		}
		period, bad := tablehttp.ParsePeriod(q)
		if bad != nil {
			bad.Write(w)
			return none, false
		}
		f, err := leadFilter(funnelSpec, q)
		if err != nil {
			refuseReport(w, log, r, err)
			return none, false
		}
		f.TenantID, f.Assignees = tid, scopeAssignees(scope.Scope)
		return query.FunnelQuery{Period: period, Filter: f}, true
	}
	return tablehttp.Report[query.FunnelRow, query.FunnelQuery]{
		ListExport: crmExport(a, funnelExportRoute, "Lead funnel", "lead-funnel", funnelSpec, funnelColumns, request),
		Fail:       reportFail(log, "funnel report"),
	}.Whole(func(ctx context.Context, q query.FunnelQuery, _ int) ([]query.FunnelRow, error) {
		return a.Queries.Reports.Funnel(ctx, q)
	})
}

func lostReasonsReport(log *slog.Logger, a app.Application) tablehttp.Report[query.LostReasonRow, query.LostReasonsQuery] {
	type row = query.LostReasonRow
	request := func(w http.ResponseWriter, r *http.Request) (query.LostReasonsQuery, bool) {
		var none query.LostReasonsQuery
		tid, scope, q, ok := reportAsk(w, r, log, a)
		if !ok {
			return none, false
		}
		period, bad := tablehttp.ParsePeriod(q)
		if bad != nil {
			bad.Write(w)
			return none, false
		}
		f, err := leadFilter(lostReasonsSpec, q)
		if err != nil {
			refuseReport(w, log, r, err)
			return none, false
		}
		f.TenantID, f.Assignees = tid, scopeAssignees(scope.Scope)
		return query.LostReasonsQuery{Period: period, Filter: f, Group: q.Get("group")}, true
	}
	return tablehttp.Report[row, query.LostReasonsQuery]{
		ListExport: crmExport(a, lostReasonsExportRoute, "Lost reasons", "lost-reasons", lostReasonsSpec, lostReasonColumns, request),
		Fail:       reportFail(log, "lost reasons report"),
		Dimensions: []tablehttp.Dimension[row]{
			{Key: "rep", Label: "Rep", IDName: "rep_membership_id", Value: func(v row) (string, string) { return v.RepID, v.Rep }},
			{Key: "source", Label: "Source", Value: func(v row) (string, string) { return v.Source, v.Source }},
		},
	}.Whole(func(ctx context.Context, q query.LostReasonsQuery, _ int) ([]row, error) {
		return a.Queries.Reports.LostReasons(ctx, q)
	})
}

func leadAgeingReport(log *slog.Logger, a app.Application, now func() time.Time) tablehttp.Report[query.LeadAgeingRow, query.LeadAgeingQuery] {
	type row = query.LeadAgeingRow
	request := func(w http.ResponseWriter, r *http.Request) (query.LeadAgeingQuery, bool) {
		var none query.LeadAgeingQuery
		tid, scope, q, ok := reportAsk(w, r, log, a)
		if !ok {
			return none, false
		}
		period, bad := tablehttp.ParsePeriod(q)
		if bad != nil {
			bad.Write(w)
			return none, false
		}
		f, err := leadFilter(leadAgeingSpec, q)
		if err != nil {
			refuseReport(w, log, r, err)
			return none, false
		}
		basis, err := oneValue(leadAgeingSpec, q, "basis", func(s string) bool { return s == "created" || s == "last_contact" })
		if err != nil {
			refuseReport(w, log, r, err)
			return none, false
		}
		f.TenantID, f.Assignees = tid, scopeAssignees(scope.Scope)
		return query.LeadAgeingQuery{AsOf: period.To, ByLastContact: basis == "last_contact", Filter: f, Group: q.Get("group")}, true
	}
	return tablehttp.Report[row, query.LeadAgeingQuery]{
		ListExport: crmExport(a, leadAgeingExportRoute, "Lead ageing", "lead-ageing", leadAgeingSpec, leadAgeingColumns, request),
		Fail:       reportFail(log, "lead ageing report"),
		Dimensions: []tablehttp.Dimension[row]{
			{Key: "rep", Label: "Rep", IDName: "rep_membership_id", Value: func(v row) (string, string) { return v.RepID, v.Rep }},
			{Key: "stage", Label: "Stage", Value: func(v row) (string, string) { return v.Stage, v.Stage }},
		},
	}.Whole(func(ctx context.Context, q query.LeadAgeingQuery, _ int) ([]row, error) {
		q.Now = now()
		return a.Queries.Reports.LeadAgeing(ctx, q)
	})
}

func callsByHourReport(log *slog.Logger, a app.Application) tablehttp.Report[query.CallHourRow, query.CallsByHourQuery] {
	request := func(w http.ResponseWriter, r *http.Request) (query.CallsByHourQuery, bool) {
		var none query.CallsByHourQuery
		tid, scope, q, ok := reportAsk(w, r, log, a)
		if !ok {
			return none, false
		}
		period, bad := tablehttp.ParsePeriod(q)
		if bad != nil {
			bad.Write(w)
			return none, false
		}
		f := query.CallFilter{TenantID: tid, Loggers: scope.loggers()}
		var err error
		if q.Has("rep") {
			f.Reps, err = callsByHourSpec.Multi(q, "rep", isMemberID)
		}
		if err == nil && q.Has("outcome") {
			f.Outcomes, err = callsByHourSpec.Multi(q, "outcome", func(s string) bool { return calllog.Outcome(s).IsValid() })
		}
		if err != nil {
			refuseReport(w, log, r, err)
			return none, false
		}
		return query.CallsByHourQuery{Period: period, Filter: f}, true
	}
	return tablehttp.Report[query.CallHourRow, query.CallsByHourQuery]{
		ListExport: crmExport(a, callsByHourExportRoute, "Calls by hour", "calls-by-hour", callsByHourSpec, callsByHourColumns, request),
		Fail:       reportFail(log, "calls by hour report"),
	}.Whole(func(ctx context.Context, q query.CallsByHourQuery, _ int) ([]query.CallHourRow, error) {
		return a.Queries.Reports.CallsByHour(ctx, q)
	})
}

// leadScope is the caller's scope as the call reports read it.
type leadScope struct{ Scope leadscope.Scope }

// loggers are the members whose calls the caller may read, nil for the whole company.
func (s leadScope) loggers() []string {
	if s.Scope.Unrestricted() {
		return nil
	}
	if members := s.Scope.Members(); len(members) > 0 {
		return members
	}
	return []string{noAssignee}
}

// callDto is one call of the company's call list.
type callDto struct {
	ID                   string    `json:"id"`
	LeadID               string    `json:"lead_id"`
	LeadName             string    `json:"lead_name"`
	Outcome              string    `json:"outcome"`
	Notes                string    `json:"notes"`
	LoggedByMembershipID string    `json:"logged_by_membership_id"`
	LoggedByName         string    `json:"logged_by_name"`
	LoggedAt             time.Time `json:"logged_at"`
}

type callListDto struct {
	Items      []callDto `json:"items"`
	HasMore    bool      `json:"has_more"`
	NextCursor string    `json:"next_cursor"`
}

// handleListCalls is GET /api/v1/crm/calls: the calls the caller's members logged on the days asked.
func handleListCalls(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, scope, params, ok := reportAsk(w, r, log, a)
		if !ok {
			return
		}
		period, bad := tablehttp.ParsePeriod(params)
		if bad != nil {
			bad.Write(w)
			return
		}
		pageSize, ok := httpanswer.PageSize(w, params.Get("page_size"))
		if !ok {
			return
		}
		q := query.ListCallsQuery{TenantID: tid, From: period.From, To: period.To, Loggers: scope.loggers(), PageSize: pageSize,
			LeadScope: scopeAssignees(scope.Scope)}
		var err error
		if q.Outcome, err = oneValue(callsSpec, params, "outcome", func(s string) bool { return calllog.Outcome(s).IsValid() }); err != nil {
			refuseReport(w, log, r, err)
			return
		}
		if raw := params.Get("lead_id"); raw != "" {
			if q.LeadID, ok = authn.CanonicalID(raw); !ok {
				httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidLeadID, "lead_id must be a UUID")
				return
			}
			// as GET leads/{leadId}/calls: a lead the caller cannot see is 404
			if _, err := readLeadDto(r.Context(), a, tid, crmlead.ID(q.LeadID)); errors.Is(err, query.ErrLeadNotFound) {
				httpanswer.WriteProblem(w, http.StatusNotFound, errCodeLeadNotFound, "")
				return
			} else if err != nil {
				reportFail(log, "crm: list calls")(w, r, fmt.Errorf("lead scope check: %w", err))
				return
			}
		}
		if raw := params.Get("logged_by"); raw != "" {
			id, ok := authn.CanonicalID(raw)
			// a member outside the caller's scope reads like one that does not exist
			if !ok || !scope.Scope.Allows(id) {
				httpanswer.WriteProblem(w, http.StatusNotFound, errCodeMemberNotFound, "")
				return
			}
			q.Loggers = []string{id}
		}
		sort, err := callsSpec.ParseSortQueryFor("", params)
		if err != nil {
			refuseReport(w, log, r, err)
			return
		}
		list := pagination.ListCrmCalls
		if q.OldestFirst = sort.Sort.Dir == listquery.Asc; q.OldestFirst {
			list = pagination.ListCrmCallsOldest
		}
		if q.Cursor, err = pagination.Decode(params.Get("cursor"), pagination.BindTenant(list, tid)); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidCursor, err.Error())
			return
		}
		page, err := a.Queries.Reports.Calls(r.Context(), q)
		if err != nil {
			reportFail(log, "crm: list calls")(w, r, fmt.Errorf("list calls: %w", err))
			return
		}
		out := callListDto{Items: make([]callDto, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor}
		for i, c := range page.Items {
			out.Items[i] = callDto{
				ID: c.ID, LeadID: c.LeadID, LeadName: c.LeadName, Outcome: c.Outcome, Notes: c.Notes,
				LoggedByMembershipID: c.LoggedBy, LoggedByName: c.LoggedByName, LoggedAt: c.LoggedAt,
			}
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

func addReportRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, verifier authn.Verifier, stampValidator authn.StampValidator, exporter *tablehttp.Exporter, requests tablehttp.Requester) {
	p := permission.IdentityPermissions.Reports.CRM
	view := authn.RequirePermission(verifier, stampValidator, p.View)
	export := authn.RequirePermission(verifier, stampValidator, p.Export)
	read := authn.RequirePermission(verifier, stampValidator, permission.IdentityPermissions.Crm.Leads.Read)
	now := func() time.Time { return exporter.Now() }
	funnels, lost := funnelReport(log, a), lostReasonsReport(log, a)
	ageing, hourly := leadAgeingReport(log, a, now), callsByHourReport(log, a)

	mux.Handle("GET /api/v1/crm/calls", authn.RejectTenantScope(read(handleListCalls(log, a))))
	mux.Handle("GET /api/v1/crm/reports/funnels", authn.RejectTenantScope(view(read(funnels.Screen(exporter)))))
	mux.Handle("POST /api/v1/crm/reports/funnels/export", authn.RejectTenantScope(view(read(export(funnels.ExportHandler(exporter, requests))))))
	mux.Handle("GET /api/v1/crm/reports/lost-reasons", authn.RejectTenantScope(view(read(lost.Screen(exporter)))))
	mux.Handle("POST /api/v1/crm/reports/lost-reasons/export", authn.RejectTenantScope(view(read(export(lost.ExportHandler(exporter, requests))))))
	mux.Handle("GET /api/v1/crm/reports/lead-ageings", authn.RejectTenantScope(view(read(ageing.Screen(exporter)))))
	mux.Handle("POST /api/v1/crm/reports/lead-ageings/export", authn.RejectTenantScope(view(read(export(ageing.ExportHandler(exporter, requests))))))
	mux.Handle("GET /api/v1/crm/reports/hourly-calls", authn.RejectTenantScope(view(read(hourly.Screen(exporter)))))
	mux.Handle("POST /api/v1/crm/reports/hourly-calls/export", authn.RejectTenantScope(view(read(export(hourly.ExportHandler(exporter, requests))))))
}
