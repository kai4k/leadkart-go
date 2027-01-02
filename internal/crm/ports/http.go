package ports

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/completenesshttp"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/calllog"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// pincodeRE mirrors the CHECK constraint on crm.crm_leads.pincode
// (Indian PIN code = 6 digits). Per reviewer M15, the HTTP handler
// MUST validate caller-supplied ?pincode= input rather than letting
// arbitrary strings reach the SQL exact-match filter (where they'd
// silently return zero rows + waste a query).
var pincodeRE = regexp.MustCompile(`^[1-9][0-9]{5}$`)

// AddRoutes registers CRM HTTP handlers on mux per Mat Ryer 2024 canon.
//
// verifier + stampValidator gate every CRM route — CRM is always
// authenticated (no anonymous lead reads). Pass (nil, nil) ONLY in test
// fixtures that exercise the route table without a real JWT verifier;
// the auth-route block then skips registration entirely.
//
// Routes registered here (all under /api/v1/crm/...):
//
//	GET    /api/v1/crm/leads                       cursor-paginated list
//	GET    /api/v1/crm/leads/{leadId}              single lead read
//	POST   /api/v1/crm/leads/{leadId}/assign       manual assignment
//	POST   /api/v1/crm/leads/{leadId}/stage        change stage
//	POST   /api/v1/crm/leads/{leadId}/temperature  change temperature
//	POST   /api/v1/crm/leads/{leadId}/calls        log a call
//	GET    /api/v1/crm/leads/{leadId}/notes        the lead's notes, newest first
//	POST   /api/v1/crm/leads/{leadId}/notes        write a note (append-only)
//	POST   /api/v1/crm/leads/{leadId}/convert      terminal-convert
//	POST   /api/v1/crm/leads/{leadId}/lose         terminal-lose
//	POST   /api/v1/crm/leads/{leadId}/reopen       lost back to contacted
//	…      /api/v1/crm/leads/{leadId}/contacts, /licences, /duplicates, /merge, /undo-convert (http_contacts_licences.go)
//	GET    /api/v1/crm/leads/{leadId}/history      audited writes that named the lead
//
// Per-handler permission gates (ADR 0036 closed-set catalog):
//
//	read:        crm.leads.read
//	assign:      crm.leads.assign
//	stage/temp/call/convert/lose: crm.leads.manage
//
// "Only my assigned leads" filter is enforced INLINE in the handlers —
// callers WITHOUT crm.leads.read_all see a SelfFilter-narrowed list,
// callers WITH it see the full set. Per ADR 0060 + Auth0 "read:any"
// canon.
func AddRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, verifier authn.Verifier, stampValidator authn.StampValidator, exporter *tablehttp.Exporter, requests tablehttp.Requester) {
	if verifier == nil || stampValidator == nil {
		// Test-fixture entry — caller only wants route-conflict
		// detection. Skipping the registrations is intentional.
		return
	}
	read := authn.RequirePermission(verifier, stampValidator, permission.IdentityPermissions.Crm.Leads.Read)
	manage := authn.RequirePermission(verifier, stampValidator, permission.IdentityPermissions.Crm.Leads.Manage)
	assign := authn.RequirePermission(verifier, stampValidator, permission.IdentityPermissions.Crm.Leads.Assign)

	mux.Handle("GET /api/v1/crm/leads", read(handleListLeads(log, a)))
	addExportRoutes(mux, log, a, verifier, stampValidator, exporter, requests)
	addReportRoutes(mux, log, a, verifier, stampValidator, exporter, requests)
	mux.Handle("POST /api/v1/crm/leads", manage(handleCreateLead(log, a)))
	mux.Handle("PATCH /api/v1/crm/leads/{leadId}", manage(handleUpdateLead(log, a)))
	mux.Handle("GET /api/v1/crm/leads/{leadId}", read(handleGetLead(log, a)))
	mux.Handle("POST /api/v1/crm/leads/{leadId}/assign", assign(handleAssignLead(log, a)))
	mux.Handle("POST /api/v1/crm/leads/bulk-assign", assign(handleBulkAssignLeads(log, a)))
	mux.Handle("POST /api/v1/crm/leads/stage-changes", manage(handleBulkChangeStage(log, a)))
	mux.Handle("POST /api/v1/crm/leads/temperature-changes", manage(handleBulkChangeTemperature(log, a)))
	mux.Handle("POST /api/v1/crm/leads/reminder-additions", manage(handleBulkAddReminders(log, a)))
	mux.Handle("GET /api/v1/crm/leads/handover-summary", read(handleHandoverSummary(log, a)))
	mux.Handle("GET /api/v1/crm/leads/{leadId}/assignments", read(handleListLeadAssignments(log, a)))
	mux.Handle("GET /api/v1/crm/leads/{leadId}/reminder-assignments", read(handleListLeadReminderAssignments(log, a)))
	mux.Handle("GET /api/v1/crm/leads/{leadId}/closed-reminders", read(handleListLeadClosedReminders(log, a)))
	mux.Handle("GET /api/v1/crm/leads/{leadId}/calls", read(handleListLeadCalls(log, a)))
	mux.Handle("GET /api/v1/crm/leads/{leadId}/history", read(handleListLeadHistory(log, a)))
	mux.Handle("POST /api/v1/crm/leads/{leadId}/stage", manage(handleChangeStage(log, a)))
	mux.Handle("POST /api/v1/crm/leads/{leadId}/temperature", manage(handleChangeTemperature(log, a)))
	mux.Handle("POST /api/v1/crm/leads/{leadId}/calls", manage(handleLogCall(log, a)))
	mux.Handle("GET /api/v1/crm/leads/{leadId}/notes", read(handleListLeadNotes(log, a)))
	mux.Handle("POST /api/v1/crm/leads/{leadId}/notes", manage(handleAddLeadNote(log, a)))
	mux.Handle("POST /api/v1/crm/leads/{leadId}/convert", manage(handleConvertLead(log, a)))
	mux.Handle("POST /api/v1/crm/leads/{leadId}/lose", manage(handleLoseLead(log, a)))
	mux.Handle("POST /api/v1/crm/leads/{leadId}/reopen", manage(handleReopenLead(log, a)))
	mux.Handle("GET /api/v1/crm/leads/{leadId}/contacts", read(handleGetLeadContacts(log, a)))
	mux.Handle("POST /api/v1/crm/leads/{leadId}/contacts", manage(handleAddLeadContact(log, a)))
	mux.Handle("PATCH /api/v1/crm/leads/{leadId}/contacts/{contactId}", manage(handleUpdateLeadContact(log, a)))
	mux.Handle("POST /api/v1/crm/leads/{leadId}/contacts/{contactId}/deactivate", manage(handleDeactivateLeadContact(log, a)))
	mux.Handle("GET /api/v1/crm/leads/{leadId}/licences", read(handleGetLeadLicences(log, a)))
	mux.Handle("PUT /api/v1/crm/leads/{leadId}/licences", manage(handleReplaceLeadLicences(log, a)))
	mux.Handle("GET /api/v1/crm/leads/{leadId}/duplicates", read(handleLeadDuplicates(log, a)))
	mux.Handle("GET /api/v1/crm/lead-duplicates", read(handleDetailDuplicates(log, a)))
	mux.Handle("POST /api/v1/crm/leads/{leadId}/merge", manage(handleMergeLead(log, a)))
	mux.Handle("POST /api/v1/crm/leads/{leadId}/undo-convert", manage(handleUndoConversion(log, a)))

	// Reminder surface — auto-created reminders (callback / mature_lead)
	// are minted off the bus / scheduler; manual creation + lifecycle
	// mutations come through here per BRD §4.6.
	mux.Handle("POST /api/v1/crm/leads/{leadId}/reminders", manage(handleCreateReminder(log, a)))
	mux.Handle("GET /api/v1/crm/reminders", read(handleListReminders(log, a)))
	mux.Handle("POST /api/v1/crm/reminders/{reminderId}/sent", manage(handleMarkReminderSent(log, a)))
	mux.Handle("POST /api/v1/crm/reminders/{reminderId}/cancel", manage(handleCancelReminder(log, a)))
	mux.Handle("POST /api/v1/crm/reminders/{reminderId}/reschedule", manage(handleRescheduleReminder(log, a)))

	// Distribution rules (marketplace 2.11): the company's rules for who a new lead goes to.
	mux.Handle("GET /api/v1/crm/distribution-rules", authn.RequireAnyPermission(verifier, stampValidator, permission.IdentityPermissions.Crm.DistributionRules.Manage, permission.IdentityPermissions.Crm.Leads.Assign)(handleGetDistributionRules(log, a)))
	mux.Handle("PUT /api/v1/crm/distribution-rules", authn.RequirePermission(verifier, stampValidator, permission.IdentityPermissions.Crm.DistributionRules.Manage)(handleSetDistributionRules(log, a)))

	// Lead settings (PBI-74): every lead reader needs them for the custom fields; writing them is its own right.
	mux.Handle("GET /api/v1/crm/lead-settings", read(handleGetLeadSettings(log, a)))
	mux.Handle("PUT /api/v1/crm/lead-settings", authn.RequirePermission(verifier, stampValidator, permission.IdentityPermissions.Crm.LeadSettings.Manage)(handleSetLeadSettings(log, a)))

	// The company's public enquiry form takes no token; what it received is read by those who see every lead.
	mux.Handle("GET /api/v1/crm/web-forms/{formKey}", handleGetWebForm(log, a))
	mux.Handle("POST /api/v1/crm/web-forms/{formKey}/enquiries", handleSubmitWebEnquiry(log, a))
	readAll := authn.RequirePermission(verifier, stampValidator, permission.IdentityPermissions.Crm.Leads.ReadAll)
	mux.Handle("GET /api/v1/crm/web-enquiries", readAll(handleListWebEnquiries(log, a)))

	// Campaigns span the company's leads, so they need both rights.
	campaignRight := authn.RequirePermission(verifier, stampValidator, permission.IdentityPermissions.Crm.Campaigns.Manage)
	mux.Handle("POST /api/v1/crm/campaigns", campaignRight(readAll(handleCreateCampaign(log, a))))
	mux.Handle("GET /api/v1/crm/campaigns", campaignRight(readAll(handleListCampaigns(log, a))))
	mux.Handle("GET /api/v1/crm/campaigns/{campaignId}", campaignRight(readAll(handleGetCampaign(log, a))))
	mux.Handle("POST /api/v1/crm/campaigns/{campaignId}/leads", campaignRight(readAll(handleAddCampaignLeads(log, a))))
	mux.Handle("GET /api/v1/crm/campaigns/{campaignId}/leads", campaignRight(readAll(handleListCampaignLeads(log, a))))
	mux.Handle("POST /api/v1/crm/campaigns/{campaignId}/close", campaignRight(readAll(handleCloseCampaign(log, a))))
}

// noAssignee is a membership id no lead or reminder can carry; a restricted
// caller whose claims hold no usable membership is scoped to it and so reaches
// nothing.
const noAssignee = "00000000-0000-0000-0000-000000000000"

// assigneeScope is THE single-lead access rule, used by every list, single-lead
// and reminder handler. It is the shared lead-scope rule (leadscope, ADR 0075):
// a caller holding crm.leads.read_all (or operator reach) is unrestricted and
// gets nil; crm.leads.read_team gets themselves plus everyone under them in the
// reporting hierarchy; everyone else gets only their own membership. A
// restricted caller sees a lead assigned to anyone outside the list exactly as a
// lead that does not exist (404), so a lead id reveals nothing. The list is
// never empty: a caller with no usable identity gets the noAssignee sentinel, so
// "restricted to nobody" can never be mistaken for "unrestricted".
//
// A scope that cannot be resolved (the hierarchy read failed) is an error, never
// an empty scope: the handlers answer 500 and log it, exactly as Orders does
// (final review N-5, ADR 0076 section 2.8). Pretending the caller sees nobody
// would show a Team Lead an empty list and a 404 on every lead with no trace.
func assigneeScope(ctx context.Context, a app.Application) ([]string, error) {
	scope, err := resolveScope(ctx, a)
	if err != nil {
		return nil, err
	}
	return scopeAssignees(scope), nil
}

// resolveScope is the one place CRM turns the caller's permissions into a
// leadscope.Scope (all, team, unassigned pool).
func resolveScope(ctx context.Context, a app.Application) (leadscope.Scope, error) {
	p := permission.IdentityPermissions.Crm.Leads
	scope, err := authn.ResolveLeadScope(ctx, a.LeadTeam, leadscope.Perms{ReadAll: p.ReadAll, ReadTeam: p.ReadTeam, ReadUnassigned: p.ReadUnassigned})
	if err != nil {
		return leadscope.Scope{}, fmt.Errorf("crm: resolve lead scope: %w", err)
	}
	return scope, nil
}

// scopeAssignees renders a scope as the assignee list the commands and the
// repositories take: nil is the whole company; otherwise the members whose
// leads are visible, plus the unassigned-pool marker (crmlead.UnassignedPool)
// when the caller sees the pool (ADR 0076 V5).
func scopeAssignees(scope leadscope.Scope) []string {
	if scope.Unrestricted() {
		return nil
	}
	members := scope.Members()
	if scope.SeesUnassigned() {
		members = append(members, crmlead.UnassignedPool)
	}
	if len(members) == 0 {
		return []string{noAssignee}
	}
	return members
}

// leftInScope lists the members who have left and whose leads the caller may see: every
// leaver of the company for an all-scope caller, the leavers inside the team otherwise. The list is
// non-nil even when empty, so "nobody" is never mistaken for "no filter".
func leftInScope(ctx context.Context, a app.Application, tid tenancy.ID, scope leadscope.Scope) ([]string, error) {
	if a.Directory == nil {
		return nil, errors.New("crm: no member directory wired")
	}
	left, err := a.Directory.LeftMemberIDs(ctx, tenancy.ID(tid))
	if err != nil {
		return nil, fmt.Errorf("crm: list left members: %w", err)
	}
	out := make([]string, 0, len(left))
	for _, id := range left {
		if scope.Allows(id) {
			out = append(out, id)
		}
	}
	return out, nil
}

// scopeOr500 resolves the caller's lead scope for a handler; when it cannot, it logs
// at ERROR, answers 500 and returns ok false.
func scopeOr500(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application) (scope []string, ok bool) {
	scope, err := assigneeScope(r.Context(), a)
	if err != nil {
		log.ErrorContext(r.Context(), "crm: lead scope unresolved", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
		return nil, false
	}
	return scope, true
}

// inScope reports whether a lead or reminder assigned to assignee is inside scope
// (nil = unrestricted).
func inScope(scope []string, assignee string) bool {
	return scope == nil || slices.Contains(scope, assignee)
}

// ----- Handlers --------------------------------------------------------------

func handleGetLead(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		tid := tenancy.ID(effTenant)
		id, ok := parseLeadID(w, r)
		if !ok {
			return
		}
		dto, err := readLeadDto(r.Context(), a, tid, id)
		switch {
		case errors.Is(err, query.ErrLeadNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeLeadNotFound, "")
			return
		case err != nil:
			log.ErrorContext(r.Context(), "crm: get lead", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, dto)
	})
}

// readLeadDto is the single-lead read shared by GET and every lead write's answer
// (ADR 0074), under the same assignee scoping: a lead assigned to someone else is
// query.ErrLeadNotFound, exactly as a lead that does not exist.
func readLeadDto(ctx context.Context, a app.Application, tid tenancy.ID, id crmlead.ID) (LeadDto, error) {
	scope, err := assigneeScope(ctx, a)
	if err != nil {
		return LeadDto{}, err
	}
	v, err := a.Queries.GetLead.Handle(ctx, query.GetLeadQuery{TenantID: tid, LeadID: id})
	if err != nil {
		return LeadDto{}, err
	}
	if !inScope(scope, v.AssigneeMembershipID) {
		return LeadDto{}, query.ErrLeadNotFound
	}
	return leadViewToDto(v), nil
}

// writeLeadResult answers a lead write (ADR 0074): the lead as GET
// /crm/leads/{leadId} returns it, to a caller who holds crm.leads.read and sees
// the lead under the assignee scoping; otherwise 204 once the write committed.
func writeLeadResult(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, tid tenancy.ID, id crmlead.ID, op string, err error) {
	httpanswer.Answer(w, r, httpanswer.Mutation[LeadDto]{
		Log: log, What: "crm: read lead after " + op, Status: http.StatusOK, Err: err,
		MapErr: func(w http.ResponseWriter, err error) { mapMutationErr(w, log, r, err, op) },
		MayRead: func(ctx context.Context) bool {
			return authn.Satisfies(ctx, permission.IdentityPermissions.Crm.Leads.Read)
		},
		Read: func(ctx context.Context) (LeadDto, error) {
			return readLeadDto(ctx, a, tid, id)
		},
		Hidden:    func(err error) bool { return errors.Is(err, query.ErrLeadNotFound) },
		WriteJSON: httpanswer.WriteJSON,
	})
}

func handleAssignLead(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		tid := tenancy.ID(effTenant)
		id, ok := parseLeadID(w, r)
		if !ok {
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		var req AssignLeadRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "request body is not valid JSON")
			return
		}
		assignee, ok := authn.CanonicalID(req.AssigneeMembershipID)
		if !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidMembershipID, "assignee_membership_id must be a UUID")
			return
		}
		ls, err := resolveScope(r.Context(), a)
		if err != nil {
			log.ErrorContext(r.Context(), "crm: lead scope unresolved", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		out, err := a.Commands.AssignLead.Handle(r.Context(), command.AssignLeadCommand{
			TenantID: tid, LeadID: id, AssigneeMembershipID: assignee,
			AssignedByMembershipID: c.MembershipID, Reason: req.Reason,
			OnlyAssignedTo: scopeAssignees(ls), Scope: ls,
		})
		switch {
		case errors.Is(err, command.ErrLeadNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeLeadNotFound, "")
			return
		case errors.Is(err, command.ErrAssigneeNotEligible):
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeAssigneeNotEligible, "the new assignee must be a current member (not one who has left) inside your scope")
			return
		case errors.Is(err, textlimit.ErrInvalid):
			writeTooLong(w, err)
			return
		case err != nil:
			log.ErrorContext(r.Context(), "crm: assign lead", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, AssignLeadResponse{
			AssignmentID:         out.AssignmentID.String(),
			AssigneeMembershipID: assignee,
		})
	})
}

func handleChangeStage(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		tid := tenancy.ID(effTenant)
		id, ok := parseLeadID(w, r)
		if !ok {
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		var req ChangeStageRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "request body is not valid JSON")
			return
		}
		stage, err := crmlead.ParseStage(req.NewStage)
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidStage, err.Error())
			return
		}
		scope, ok := scopeOr500(w, r, log, a)
		if !ok {
			return
		}
		err = a.Commands.ChangeLeadStage.Handle(r.Context(), command.ChangeLeadStageCommand{
			TenantID: tid, LeadID: id, NewStage: stage, ChangedByMembershipID: c.MembershipID, Reason: req.Reason,
			OnlyAssignedTo: scope,
		})
		writeLeadResult(w, log, r, a, tid, id, "change stage", err)
	})
}

func handleChangeTemperature(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		tid := tenancy.ID(effTenant)
		id, ok := parseLeadID(w, r)
		if !ok {
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		var req ChangeTemperatureRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "request body is not valid JSON")
			return
		}
		temp, err := crmlead.ParseTemperature(req.NewTemperature)
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidTemperature, err.Error())
			return
		}
		scope, ok := scopeOr500(w, r, log, a)
		if !ok {
			return
		}
		err = a.Commands.ChangeLeadTemperature.Handle(r.Context(), command.ChangeLeadTemperatureCommand{
			TenantID: tid, LeadID: id, NewTemperature: temp, ChangedByMembershipID: c.MembershipID,
			OnlyAssignedTo: scope,
		})
		writeLeadResult(w, log, r, a, tid, id, "change temperature", err)
	})
}

func handleLogCall(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		tid := tenancy.ID(effTenant)
		id, ok := parseLeadID(w, r)
		if !ok {
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		var req LogCallRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "request body is not valid JSON")
			return
		}
		outcome, err := calllog.ParseOutcome(req.Outcome)
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidOutcome, err.Error())
			return
		}
		window, ok := req.callbackWindow()
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeInvalidCallbackWindow, "callback_window_start_at and callback_window_end_at come together, the end after the start")
			return
		}
		scope, ok := scopeOr500(w, r, log, a)
		if !ok {
			return
		}
		out, err := a.Commands.LogCall.Handle(r.Context(), command.LogCallCommand{
			TenantID: tid, LeadID: id, Outcome: outcome, Notes: req.Notes, LoggedByMembershipID: c.MembershipID,
			CallbackWindow: window, OnlyAssignedTo: scope,
		})
		if completenesshttp.WriteProblem(w, err) { // a lead without a phone cannot be called
			return
		}
		switch {
		case errors.Is(err, command.ErrLeadNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeLeadNotFound, "")
			return
		case errors.Is(err, command.ErrLeadTerminal):
			httpanswer.WriteProblem(w, http.StatusConflict, errCodeLeadTerminal, "")
			return
		case errors.Is(err, textlimit.ErrInvalid):
			writeTooLong(w, err)
			return
		case err != nil:
			log.ErrorContext(r.Context(), "crm: log call", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusCreated, LogCallResponse{CallID: out.CallID.String()})
	})
}

func handleConvertLead(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		tid := tenancy.ID(effTenant)
		id, ok := parseLeadID(w, r)
		if !ok {
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		scope, ok := scopeOr500(w, r, log, a)
		if !ok {
			return
		}
		err := a.Commands.ConvertLead.Handle(r.Context(), command.ConvertLeadCommand{
			TenantID: tid, LeadID: id, ConvertedByMembershipID: c.MembershipID,
			OnlyAssignedTo: scope,
		})
		writeLeadResult(w, log, r, a, tid, id, "convert lead", err)
	})
}

func handleLoseLead(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		tid := tenancy.ID(effTenant)
		id, ok := parseLeadID(w, r)
		if !ok {
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		var req LoseLeadRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "request body is not valid JSON")
			return
		}
		if req.ReasonCode == "" {
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeReasonRequired, "reason_code is required for lose")
			return
		}
		code, err := crmlead.ParseLostReasonCode(req.ReasonCode)
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeInvalidReasonCode, "")
			return
		}
		if code == crmlead.LostOther && strings.TrimSpace(req.Reason) == "" {
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeReasonRequired, "reason is required for reason_code other")
			return
		}
		scope, ok := scopeOr500(w, r, log, a)
		if !ok {
			return
		}
		err = a.Commands.LoseLead.Handle(r.Context(), command.LoseLeadCommand{
			TenantID: tid, LeadID: id, LostByMembershipID: c.MembershipID, ReasonCode: code, Reason: req.Reason,
			OnlyAssignedTo: scope,
		})
		writeLeadResult(w, log, r, a, tid, id, "lose lead", err)
	})
}

func handleReopenLead(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		tid := tenancy.ID(effTenant)
		id, ok := parseLeadID(w, r)
		if !ok {
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		scope, ok := scopeOr500(w, r, log, a)
		if !ok {
			return
		}
		err := a.Commands.ReopenLead.Handle(r.Context(), command.ReopenLeadCommand{
			TenantID: tid, LeadID: id, ReopenedByMembershipID: c.MembershipID, OnlyAssignedTo: scope,
		})
		writeLeadResult(w, log, r, a, tid, id, "reopen lead", err)
	})
}

// ----- Helpers --------------------------------------------------------------

func parseLeadID(w http.ResponseWriter, r *http.Request) (crmlead.ID, bool) {
	id, ok := authn.CanonicalID(r.PathValue("leadId"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidLeadID, "leadId path parameter must be a UUID")
		return "", false
	}
	return crmlead.ID(id), true
}

// writeTooLong answers 422 with the text refusal's own code: "<field>_too_long"
// for a text over its limit, "<field>_invalid_characters" for one holding U+0000.
func writeTooLong(w http.ResponseWriter, err error) {
	te, _ := textlimit.Of(err)
	httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, te.Code(), te.Error())
}

// mapMutationErr maps a failed lead write (err is never nil); success is [writeLeadResult].
func mapMutationErr(w http.ResponseWriter, log *slog.Logger, r *http.Request, err error, op string) {
	switch {
	case errors.Is(err, command.ErrLeadNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeLeadNotFound, "")
	case errors.Is(err, command.ErrLeadTerminal):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeLeadTerminal, "")
	case errors.Is(err, crmlead.ErrMerged):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeLeadMerged, "")
	case errors.Is(err, crmlead.ErrMergeLoserConverted):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeMergeLoserConverted, "a converted lead cannot be merged away; merge the other lead into it")
	case errors.Is(err, crmlead.ErrNotConverted):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeLeadNotConverted, "")
	case errors.Is(err, crmlead.ErrConversionTooOld):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeConversionTooOld, "a conversion can be undone for 7 days")
	case errors.Is(err, crmlead.ErrConversionUndoPending):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeConversionUndoPending, "")
	case errors.Is(err, command.ErrLeadNotLost):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeLeadNotLost, "")
	case errors.Is(err, textlimit.ErrInvalid):
		writeTooLong(w, err)
	case errors.Is(err, crmlead.ErrInvalid):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeInvalidStage, err.Error())
	case errors.Is(err, crmlead.ErrTerminal):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeLeadTerminal, "")
	default:
		log.ErrorContext(r.Context(), "crm: "+op, "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
	}
}

// extraText is one text entry of a lead's supplementary profile, "" when absent.
func extraText(extra map[string]any, key string) string {
	s, _ := extra[key].(string)
	return s
}

// leadViewToDto maps the app-layer read View to the wire DTO (1:1).
// Per STRICT CQRS the write aggregate never reaches the port — the
// projection lives in query.projectLead; this is a trivial copy.
func leadViewToDto(v query.LeadView) LeadDto {
	var phone *string
	if v.PhoneE164 != "" {
		phone = &v.PhoneE164
	}
	return LeadDto{
		ID:                         v.ID,
		TenantID:                   v.TenantID,
		Stage:                      v.Stage,
		Temperature:                v.Temperature,
		ContactName:                v.ContactName,
		PhoneE164:                  phone,
		City:                       v.City,
		District:                   v.District,
		StateCode:                  v.StateCode,
		State:                      v.State,
		Pincode:                    v.Pincode,
		BusinessType:               v.BusinessType,
		MedicineSystem:             v.MedicineSystem,
		OrderValue:                 v.OrderValue,
		BuyTimeline:                v.BuyTimeline,
		HasDrugLicence:             v.HasDrugLicence,
		HasGst:                     v.HasGst,
		GstVerified:                v.GstVerified,
		ProductRanges:              v.ProductRanges,
		DosageForms:                v.DosageForms,
		GSTIN:                      v.GSTIN,
		AddressLine1:               v.AddressLine1,
		AddressLine2:               v.AddressLine2,
		DrugLicenceNumbers:         v.DrugLicenceNumbers,
		ContactPerson:              v.ContactPerson,
		Email:                      extraText(v.ExtraProfile, "email"),
		PanNumber:                  extraText(v.ExtraProfile, "pan_number"),
		Tags:                       v.Tags,
		CustomFields:               v.CustomFields,
		ExtraProfile:               v.ExtraProfile,
		AssigneeMembershipID:       v.AssigneeMembershipID,
		AssignedAt:                 v.AssignedAt,
		Source:                     v.Source,
		SourcePurchaseID:           v.SourcePurchaseID,
		SourcePlatformLeadID:       v.SourcePlatformLeadID,
		ImportID:                   v.ImportID,
		ConvertedAt:                v.ConvertedAt,
		ConvertedByMembershipID:    v.ConvertedByMembershipID,
		LostAt:                     v.LostAt,
		LostByMembershipID:         v.LostByMembershipID,
		LostReason:                 v.LostReason,
		LostReasonCode:             v.LostReasonCode,
		Channel:                    v.Channel,
		Campaign:                   v.Campaign,
		MergedIntoID:               v.MergedIntoID,
		ConversionUndo:             v.ConversionUndo,
		ConversionUndoFailedReason: v.ConversionUndoFailedReason,
		NextStages:                 v.NextStages,
		ConversionUndoUntil:        v.ConversionUndoUntil,
		CreatedAt:                  v.CreatedAt,
		CreatedByMembershipID:      v.CreatedByMembershipID,

		LastContactedAt: v.LastContactedAt, NextFollowUpAt: v.NextFollowUpAt,
		ProfileUpdatedAt:             v.ProfileUpdatedAt,
		ProfileUpdatedByMembershipID: v.ProfileUpdatedByMembershipID,

		MissingFields: completeness.GapsOf(completeness.KindCustomer, v.MissingFields),
		Incomplete:    len(v.MissingFields) > 0,
	}
}
