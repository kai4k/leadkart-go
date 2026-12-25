package ports

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
)

// The POST route that asks for the lead list's file (ADR 0094).
const leadsExportRoute = "POST /api/v1/crm/leads/export"

// The POST route that asks for the follow-ups worklist's file.
const remindersExportRoute = "POST /api/v1/crm/reminders/export"

// remindersExport is the follow-ups worklist's export: the list's own request and query handler, so the file holds
// the caller's scope. names is read by the build job alone.
func remindersExport(log *slog.Logger, a app.Application, names query.MemberNameReader) tablehttp.ListExport[reminderExportRow, query.ListFollowUpsQuery] {
	p := permission.IdentityPermissions.Crm.Leads
	return tablehttp.ListExport[reminderExportRow, query.ListFollowUpsQuery]{
		Route: remindersExportRoute, Name: "Follow-ups", Stem: "follow-ups", Permissions: []string{p.Export, p.Read},
		IfHeld: []string{p.ReadAll, p.ReadTeam, p.ReadUnassigned},
		Spec:   followUpsList, TextParams: []string{"name", "phone"}, Columns: reminderExportColumns,
		Note: func(ctx context.Context, o tablehttp.Outcome) {
			authn.NoteExport(ctx, authn.ExportRecord{Format: string(o.Format), Rows: o.Rows, Params: o.Params})
		},
		Request: func(w http.ResponseWriter, r *http.Request) (query.ListFollowUpsQuery, bool) {
			return listRemindersRequest(w, r, log, a)
		},
		Count: a.Queries.ListFollowUps.Count,
		Refusal: func(err error) error {
			if errors.Is(err, query.ErrSearchTooBroad) {
				return &tablehttp.Refusal{Status: http.StatusBadRequest, Code: errCodeSearchTooBroad, Message: "the search names too many leads: type more of the name or number"}
			}
			return err
		},
		Offset: func(ctx context.Context) (int, error) {
			tid, _, ok := authn.ExportCaller(ctx)
			if !ok {
				return 0, errors.New("the ask has no caller")
			}
			return a.Queries.ListLeads.CompanyOffsetMinutes(ctx, tid)
		},
		Page: func(ctx context.Context, q query.ListFollowUpsQuery) ([]reminderExportRow, string, error) {
			page, err := a.Queries.ListFollowUps.Handle(ctx, q)
			if err != nil {
				return nil, "", err
			}
			rows, err := withAssigneeNames(ctx, names, q, page.Items)
			if !page.HasMore {
				page.NextCursor = ""
			}
			return rows, page.NextCursor, err
		},
	}
}

// withAssigneeNames names the page's reminded members in one read.
func withAssigneeNames(ctx context.Context, names query.MemberNameReader, q query.ListFollowUpsQuery, reminders []query.ReminderView) ([]reminderExportRow, error) {
	ids := make([]string, 0, len(reminders))
	for _, r := range reminders {
		if r.AssignedToMembershipID != "" {
			ids = append(ids, r.AssignedToMembershipID)
		}
	}
	var byID map[string]string
	if len(ids) > 0 {
		var err error
		if byID, err = names.MemberNames(ctx, q.TenantID, ids); err != nil {
			return nil, fmt.Errorf("assignee names: %w", err)
		}
	}
	rows := make([]reminderExportRow, len(reminders))
	for i, r := range reminders {
		rows[i] = reminderExportRow{ReminderView: r, Assignee: byID[r.AssignedToMembershipID]}
	}
	return rows, nil
}

// leadsExport is the lead list's export: the list's own request and query handler, so the file holds
// the caller's scope. names is read by the build job alone.
func leadsExport(log *slog.Logger, a app.Application, names query.MemberNameReader) tablehttp.ListExport[leadExportRow, query.ListLeadsQuery] {
	p := permission.IdentityPermissions.Crm.Leads
	return tablehttp.ListExport[leadExportRow, query.ListLeadsQuery]{
		Route: leadsExportRoute, Name: "Leads", Stem: "leads", Permissions: []string{p.Export, p.Read},
		IfHeld: []string{p.ReadAll, p.ReadTeam, p.ReadUnassigned},
		Spec:   leadsList, TextParams: []string{"name", "q", "city", "pincode", "district", "product_range", "dosage_form", "gstin"}, Columns: leadExportColumns,
		Note: func(ctx context.Context, o tablehttp.Outcome) {
			authn.NoteExport(ctx, authn.ExportRecord{Format: string(o.Format), Rows: o.Rows, Params: o.Params})
		},
		Request: func(w http.ResponseWriter, r *http.Request) (query.ListLeadsQuery, bool) {
			return leadsListRequest(w, r, log, a)
		},
		Count: a.Queries.ListLeads.Count,
		Offset: func(ctx context.Context) (int, error) {
			tid, _, ok := authn.ExportCaller(ctx)
			if !ok {
				return 0, errors.New("the ask has no caller")
			}
			return a.Queries.ListLeads.CompanyOffsetMinutes(ctx, tid)
		},
		Page: func(ctx context.Context, q query.ListLeadsQuery) ([]leadExportRow, string, error) {
			page, err := a.Queries.ListLeads.Handle(ctx, q)
			if err != nil {
				return nil, "", err
			}
			rows, err := withOwnerNames(ctx, names, q, page.Items)
			if !page.HasMore {
				page.NextCursor = ""
			}
			return rows, page.NextCursor, err
		},
	}
}

// withOwnerNames names the page's owners in one read.
func withOwnerNames(ctx context.Context, names query.MemberNameReader, q query.ListLeadsQuery, leads []query.LeadView) ([]leadExportRow, error) {
	ids := make([]string, 0, len(leads))
	for _, l := range leads {
		if l.AssigneeMembershipID != "" {
			ids = append(ids, l.AssigneeMembershipID)
		}
	}
	var byID map[string]string
	if len(ids) > 0 {
		var err error
		if byID, err = names.MemberNames(ctx, q.TenantID, ids); err != nil {
			return nil, fmt.Errorf("owner names: %w", err)
		}
	}
	rows := make([]leadExportRow, len(leads))
	for i, l := range leads {
		rows[i] = leadExportRow{LeadView: l, Owner: byID[l.AssigneeMembershipID]}
	}
	return rows, nil
}

// addExportRoutes registers the export route: the list's read permission and its export one.
func addExportRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, verifier authn.Verifier, stampValidator authn.StampValidator, exporter *tablehttp.Exporter, requests tablehttp.Requester) {
	p := permission.IdentityPermissions.Crm.Leads
	read := authn.RequirePermission(verifier, stampValidator, p.Read)
	export := authn.RequirePermission(verifier, stampValidator, p.Export)
	mux.Handle("POST /api/v1/crm/leads/export", authn.RejectTenantScope(read(export(leadsExport(log, a, nil).Handler(exporter, requests)))))
	mux.Handle("POST /api/v1/crm/reminders/export", authn.RejectTenantScope(read(export(remindersExport(log, a, nil).Handler(exporter, requests)))))
}

// ExportBuilders are the builders of the CRM lists' files, for the export job and the download.
func ExportBuilders(exporter *tablehttp.Exporter, a app.Application, names query.MemberNameReader, log *slog.Logger) []tablehttp.Builder {
	return []tablehttp.Builder{
		leadsExport(log, a, names).Builder(exporter), remindersExport(log, a, names).Builder(exporter),
		funnelReport(log, a).Builder(exporter), lostReasonsReport(log, a).Builder(exporter),
		leadAgeingReport(log, a, exporter.Now).Builder(exporter), callsByHourReport(log, a).Builder(exporter),
	}
}
