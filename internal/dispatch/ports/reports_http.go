// reports_http.go — the dispatch register (PBI-35).

package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/dispatch/app"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/query"
)

const registerExportRoute = "POST /api/v1/dispatch/reports/dispatch-registers/export"

// registerRequest reads the register's period, filters and the caller's orders scope.
func registerRequest(log *slog.Logger, a app.Application) func(http.ResponseWriter, *http.Request) (query.DispatchRegisterQuery, bool) {
	return func(w http.ResponseWriter, r *http.Request) (query.DispatchRegisterQuery, bool) {
		var none query.DispatchRegisterQuery
		tid, ok := tenancy.FromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusForbidden, errCodeForbidden, "")
			return none, false
		}
		q := r.URL.Query()
		period, refusal := tablehttp.ParsePeriod(q)
		if refusal != nil {
			refusal.Write(w)
			return none, false
		}
		out := query.DispatchRegisterQuery{TenantID: tid, Period: period, Carrier: strings.TrimSpace(q.Get("carrier")), Status: q.Get("status")}
		bad := map[string][]string{}
		if utf8.RuneCountInString(out.Carrier) > maxCarrierChars {
			bad["carrier"] = []string{"not_allowed"}
		}
		if out.Status != "" && !validStatus(out.Status) {
			bad["status"] = []string{"not_allowed"}
		}
		if v := q.Get("late_only"); v != "" {
			late, err := strconv.ParseBool(v)
			if err != nil {
				bad["late_only"] = []string{"not_allowed"}
			}
			out.LateOnly = late
		}
		if len(bad) > 0 {
			httpanswer.WriteFieldErrors(w, http.StatusBadRequest, errCodeInvalidFilter, bad)
			return none, false
		}
		scope, err := notesScope(r.Context(), a)
		if err != nil {
			log.ErrorContext(r.Context(), "dispatch: register: scope", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return none, false
		}
		out.Scope = scope
		return out, true
	}
}

func registerColumn(key, label string, kind tablehttp.Kind, priority int, value func(query.DispatchRegisterRow) tablehttp.Cell) tablehttp.Column[query.DispatchRegisterRow] {
	return tablehttp.Column[query.DispatchRegisterRow]{ColumnMeta: tablehttp.ColumnMeta{Key: key, Label: label, Kind: kind, Priority: priority}, Value: value}
}

func registerColumns(int) []tablehttp.Column[query.DispatchRegisterRow] {
	type row = query.DispatchRegisterRow
	date := func(key, label string, priority int, value func(row) time.Time) tablehttp.Column[row] {
		return registerColumn(key, label, tablehttp.KindDate, priority, func(v row) tablehttp.Cell { return tablehttp.Date(value(v)) })
	}
	text := func(key, label string, priority int, value func(row) string) tablehttp.Column[row] {
		return registerColumn(key, label, tablehttp.KindText, priority, func(v row) tablehttp.Cell { return tablehttp.Text(value(v)) })
	}
	// a withdrawn note is listed and its parcel never counted
	parcel := func(key, label string, priority int, value func(row) int64) tablehttp.Column[row] {
		c := registerColumn(key, label, tablehttp.KindQuantity, priority, func(v row) tablehttp.Cell {
			if v.Status == "withdrawn" {
				return tablehttp.Empty(tablehttp.KindQuantity)
			}
			return tablehttp.Quantity(value(v))
		})
		c.Total = true
		return c
	}
	return []tablehttp.Column[row]{
		date("created", "Note date", 2, func(v row) time.Time { return v.Created }),
		text("order_number", "Order", 1, func(v row) string { return v.OrderNumber }),
		text("customer", "Customer", 1, func(v row) string { return v.Customer }),
		text("city", "City", 3, func(v row) string { return v.City }),
		text("carrier", "Carrier", 2, func(v row) string { return v.Carrier }),
		text("docket", "Docket", 2, func(v row) string { return v.Docket }),
		parcel("boxes", "Boxes", 2, func(v row) int64 { return int64(v.Boxes) }),
		parcel("weight_grams", "Weight (g)", 3, func(v row) int64 { return v.WeightGrams }),
		date("packed", "Packed", 3, func(v row) time.Time { return v.Packed }),
		date("dispatched", "Dispatched", 1, func(v row) time.Time { return v.Dispatched }),
		date("expected", "Expected", 3, func(v row) time.Time { return v.Expected }),
		date("delivered", "Delivered", 1, func(v row) time.Time { return v.Delivered }),
		registerColumn("days_in_transit", "Days in transit", tablehttp.KindQuantity, 2, func(v row) tablehttp.Cell {
			if v.DaysInTransit == nil {
				return tablehttp.Empty(tablehttp.KindQuantity)
			}
			return tablehttp.Quantity(int64(*v.DaysInTransit))
		}),
		registerColumn("late", "Late", tablehttp.KindFlag, 1, func(v row) tablehttp.Cell { return tablehttp.Flag(v.Late) }),
		text("status", "Status", 1, func(v row) string { return v.Status }),
	}
}

func registerReport(log *slog.Logger, a app.Application, exporter *tablehttp.Exporter) tablehttp.Report[query.DispatchRegisterRow, query.DispatchRegisterQuery] {
	type row = query.DispatchRegisterRow
	p := permission.IdentityPermissions.Reports.Dispatch
	scope := permission.IdentityPermissions.Orders.Orders
	return tablehttp.Report[row, query.DispatchRegisterQuery]{
		ListExport: tablehttp.ListExport[row, query.DispatchRegisterQuery]{
			Route: registerExportRoute, Name: "Dispatch register", Stem: "dispatch-registers",
			Permissions: []string{p.Export, p.View, permission.IdentityPermissions.Dispatch.ConsignmentNotes.Read},
			// cut to the orders lead scope, so a file built wider is not served after it shrinks
			IfHeld: []string{scope.ReadAll, scope.ReadTeam},
			Spec:   registerSpec, Columns: registerColumns, TextParams: []string{"carrier"},
			Note: func(ctx context.Context, o tablehttp.Outcome) {
				authn.NoteExport(ctx, authn.ExportRecord{Format: string(o.Format), Rows: o.Rows, Params: o.Params})
			},
			Request: registerRequest(log, a),
			Offset: func(ctx context.Context) (int, error) {
				tid, _, ok := authn.ExportCaller(ctx)
				if !ok {
					return 0, errors.New("the ask has no caller")
				}
				return a.BusinessDay.OffsetMinutes(ctx, tid)
			},
		},
		Ref: func(v row) *tablehttp.Ref { return &tablehttp.Ref{Kind: "order", ID: v.OrderID} },
		Fail: func(w http.ResponseWriter, r *http.Request, err error) {
			log.ErrorContext(r.Context(), "dispatch register report", slog.Any("error", err))
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
		},
		Dimensions: []tablehttp.Dimension[row]{
			{Key: "carrier", Label: "Carrier", Value: func(v row) (string, string) { return v.Carrier, v.Carrier }},
			{Key: "customer", Label: "Customer", IDName: "customer_lead_id", Value: func(v row) (string, string) { return v.CustomerLeadID, v.Customer }},
			{Key: "status", Label: "Status", Value: func(v row) (string, string) { return v.Status, v.Status }},
		},
	}.Whole(func(ctx context.Context, q query.DispatchRegisterQuery, limit int) ([]row, error) {
		q.Now, q.Limit = exporter.Now(), limit
		return a.Queries.DispatchRegister.Handle(ctx, q)
	})
}

// ExportBuilders are the dispatch files the exports job builds.
func ExportBuilders(exporter *tablehttp.Exporter, a app.Application, log *slog.Logger) []tablehttp.Builder {
	return []tablehttp.Builder{registerReport(log, a, exporter).Builder(exporter)}
}

func addReportRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, verifier authn.Verifier, stampValidator authn.StampValidator, exporter *tablehttp.Exporter, requests tablehttp.Requester) {
	p := permission.IdentityPermissions.Reports.Dispatch
	view := authn.RequirePermission(verifier, stampValidator, p.View)
	export := authn.RequirePermission(verifier, stampValidator, p.Export)
	read := authn.RequirePermission(verifier, stampValidator, permission.IdentityPermissions.Dispatch.ConsignmentNotes.Read)
	register := registerReport(log, a, exporter)
	mux.Handle("GET /api/v1/dispatch/reports/dispatch-registers", authn.RejectTenantScope(view(read(register.Screen(exporter)))))
	mux.Handle("POST /api/v1/dispatch/reports/dispatch-registers/export", authn.RejectTenantScope(view(read(export(register.ExportHandler(exporter, requests))))))
}
