package ports

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	cmdquery "github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/app/query/querytest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory/assignmenthistorytest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/calllog"
	"github.com/leadkart/leadkart-go/internal/crm/domain/calllog/calllogtest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead/crmleadtest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadsettings/leadsettingstest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder/remindertest"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/stretchr/testify/require"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// importedCustomer adds a customer a workbook import created, with no phone, to the world.
func (w *accessWorld) importedCustomer(t *testing.T) *crmlead.CrmLead {
	t.Helper()
	l, err := crmlead.NewImported(crmlead.ID(uuid.NewString()), tenancy.ID(w.tenantID),
		crmlead.Profile{ContactName: "Sharma Medicals", City: "Pune", GSTIN: "27ABCDE1234F1Z5", AddressLine1: "Shop 4"},
		bulkimport.Origin{ImportID: uuid.New(), SourceKey: "C1"}, w.owner, uuid.Nil, time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	require.NoError(t, w.leads.Add(t.Context(), l))
	return l
}

func TestLogCall_LeadWithoutPhoneIsMissingField(t *testing.T) {
	t.Parallel()
	w := newAccessWorld(t)
	l := w.importedCustomer(t)
	c := w.claims(w.owner, permission.IdentityPermissions.Crm.Leads.ReadAll)
	r := httptest.NewRequestWithContext(h8Ctx(t.Context(), c), http.MethodPost, "/", strings.NewReader(`{"outcome":"connected"}`))
	r.SetPathValue("leadId", l.ID().String())
	rec := httptest.NewRecorder()
	handleLogCall(silentLog(), w.app).ServeHTTP(rec, r)

	require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
	var body struct {
		Error   string         `json:"error"`
		Missing map[string]any `json:"missing"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, "missing_field", body.Error)
	require.Equal(t, map[string]any{"kind": "customer", "record_id": l.ID().String(), "record_name": "Sharma Medicals",
		"field": "phone", "action": "calling"}, body.Missing)
}

func TestLeadDto_SourceImportedAndMissingFields(t *testing.T) {
	t.Parallel()
	w := newAccessWorld(t)
	l := w.importedCustomer(t)
	c := w.claims(w.owner, permission.IdentityPermissions.Crm.Leads.ReadAll)
	r := httptest.NewRequestWithContext(h8Ctx(t.Context(), c), http.MethodGet, "/", nil)
	r.SetPathValue("leadId", l.ID().String())
	rec := httptest.NewRecorder()
	handleGetLead(silentLog(), w.app).ServeHTTP(rec, r)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var got map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Equal(t, "imported", got["source"])
	require.Equal(t, l.ImportID(), got["import_id"])
	require.Nil(t, got["phone_e164"], "an imported customer may have no phone")
	require.Contains(t, got, "phone_e164")
	require.Equal(t, "27ABCDE1234F1Z5", got["gstin"])
	require.Equal(t, "Shop 4", got["address_line1"])
	require.Equal(t, true, got["incomplete"])
	require.Equal(t, []any{
		map[string]any{"field": "phone", "blocks": []any{"calling"}},
		map[string]any{"field": "pincode", "blocks": []any{"dispatch"}},
		map[string]any{"field": "state_code", "blocks": []any{"quoting", "invoicing"}},
		map[string]any{"field": "owner", "blocks": []any{}},
	}, got["missing_fields"])
}

// Review t4 I1: a prospect names the gaps its actions enforce, at any stage (dispatch refuses a lead
// without an address or a pincode, quoting and invoicing one without a state).
func TestLeadDto_AProspectNamesTheGapsItsActionsEnforce(t *testing.T) {
	t.Parallel()
	w := newAccessWorld(t)
	r := httptest.NewRequestWithContext(h8Ctx(t.Context(), w.claims(w.owner)), http.MethodGet, "/", nil)
	r.SetPathValue("leadId", w.leadID)
	rec := httptest.NewRecorder()
	handleGetLead(silentLog(), w.app).ServeHTTP(rec, r)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var got map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Equal(t, "+919812345678", got["phone_e164"])
	require.Equal(t, true, got["incomplete"])
	require.Equal(t, []any{"contacted"}, got["next_stages"])
	require.Equal(t, []any{
		map[string]any{"field": "pincode", "blocks": []any{"dispatch"}},
		map[string]any{"field": "address", "blocks": []any{"dispatch"}},
		map[string]any{"field": "state_code", "blocks": []any{"quoting", "invoicing"}},
	}, got["missing_fields"])
}

func TestLogCall_CallbackWindowBothOrNeither(t *testing.T) {
	t.Parallel()
	const start, end = `"2026-12-20T09:00:00Z"`, `"2026-12-20T11:00:00Z"`
	for name, tc := range map[string]struct {
		body string
		want int
		code string
	}{
		"neither":          {`{"outcome":"callback_requested"}`, http.StatusCreated, ""},
		"both":             {`{"outcome":"callback_requested","callback_window_start_at":` + start + `,"callback_window_end_at":` + end + `}`, http.StatusCreated, ""},
		"start alone":      {`{"outcome":"callback_requested","callback_window_start_at":` + start + `}`, http.StatusUnprocessableEntity, "invalid_callback_window"},
		"end alone":        {`{"outcome":"callback_requested","callback_window_end_at":` + end + `}`, http.StatusUnprocessableEntity, "invalid_callback_window"},
		"end before":       {`{"outcome":"callback_requested","callback_window_start_at":` + end + `,"callback_window_end_at":` + start + `}`, http.StatusUnprocessableEntity, "invalid_callback_window"},
		"end equals start": {`{"outcome":"callback_requested","callback_window_start_at":` + start + `,"callback_window_end_at":` + start + `}`, http.StatusUnprocessableEntity, "invalid_callback_window"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newAccessWorld(t)
			l := w.lead(t)
			c := w.claims(w.owner, permission.IdentityPermissions.Crm.Leads.ReadAll)
			r := httptest.NewRequestWithContext(h8Ctx(t.Context(), c), http.MethodPost, "/", strings.NewReader(tc.body))
			r.SetPathValue("leadId", l.ID().String())
			rec := httptest.NewRecorder()
			handleLogCall(silentLog(), w.app).ServeHTTP(rec, r)
			require.Equal(t, tc.want, rec.Code, rec.Body.String())
			if tc.code != "" {
				require.Contains(t, rec.Body.String(), tc.code)
			}
		})
	}
}

// The single-lead access rule: a caller holding crm.leads.read_all (or operator
// reach) reaches any lead of the tenant; everyone else only a lead assigned to
// their own membership, and any other lead answers 404 exactly like a lead
// that does not exist.

type inlineUoW struct{}

func (inlineUoW) WithinTx(ctx context.Context, _ pg.TxScope, fn func(ctx context.Context) error) error {
	return fn(ctx)
}

type accessWorld struct {
	tenantID  string
	leads     *crmleadtest.FakeRepository
	reminders *remindertest.FakeRepository
	app       app.Application
	owner     string // membership the lead and the reminder are assigned to
	other     string // another member of the tenant
	leadID    string
	remID     string
}

func newAccessWorld(t *testing.T) *accessWorld {
	t.Helper()
	w := &accessWorld{
		tenantID:  uuid.NewString(),
		leads:     crmleadtest.NewFakeRepository(),
		reminders: remindertest.NewFakeRepository(),
		owner:     uuid.NewString(),
		other:     uuid.NewString(),
	}
	now := func() time.Time { return time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC) }
	l, err := crmlead.New(crmlead.ID(uuid.NewString()), tenancy.ID(w.tenantID), crmlead.Profile{ContactName: "Chemist", PhoneE164: "+919812345678"}, w.owner, now())
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Assign(w.owner, w.owner, "seed", now()); err != nil {
		t.Fatal(err)
	}
	if err := w.leads.Add(t.Context(), l); err != nil {
		t.Fatal(err)
	}
	w.leadID = l.ID().String()
	rem, err := reminder.NewManualReminder(reminder.ID(uuid.NewString()), tenancy.ID(w.tenantID), l.ID(), w.owner, w.owner, now().Add(time.Hour), "call back", now())
	if err != nil {
		t.Fatal(err)
	}
	if err := w.reminders.Add(t.Context(), rem); err != nil {
		t.Fatal(err)
	}
	w.remID = rem.ID().String()
	calls := calllogtest.NewFakeRepository()
	history := assignmenthistorytest.NewFakeRepository()
	assign := command.NewAssignLeadHandler(w.leads, history, w.reminders, inlineUoW{}, fakeDirectory{}, now, func() assignmenthistory.ID { return assignmenthistory.ID(uuid.NewString()) })
	w.app = app.Application{
		Commands: app.Commands{
			BulkAssignLeads:       command.NewBulkAssignLeadsHandler(assign, w.leads, inlineUoW{}, uuid.NewString),
			AssignLead:            assign,
			CreateLead:            command.NewCreateLeadHandler(w.leads, w.leads, history, leadsettingstest.NewFakeRepository(), crmleadtest.InlineTenantUoW{}, fakeDirectory{}, now, func() crmlead.ID { return crmlead.ID(uuid.NewString()) }, func() assignmenthistory.ID { return assignmenthistory.ID(uuid.NewString()) }),
			UpdateLeadProfile:     command.NewUpdateLeadProfileHandler(w.leads, w.leads, leadsettingstest.NewFakeRepository(), crmleadtest.InlineTenantUoW{}, now),
			ChangeLeadStage:       command.NewChangeLeadStageHandler(w.leads, now),
			ChangeLeadTemperature: command.NewChangeLeadTemperatureHandler(w.leads, now),
			LogCall:               command.NewLogCallHandler(w.leads, calls, crmleadtest.InlineTenantUoW{}, now, func() calllog.ID { return calllog.ID(uuid.NewString()) }),
			ConvertLead:           command.NewConvertLeadHandler(w.leads, now),
			LoseLead:              command.NewLoseLeadHandler(w.leads, now),
			CreateReminder:        command.NewCreateReminderHandler(w.leads, w.reminders, crmleadtest.InlineTenantUoW{}, now, func() reminder.ID { return reminder.ID(uuid.NewString()) }),
			MarkReminderSent:      command.NewMarkReminderSentHandler(w.reminders, w.leads, now),
			CancelReminder:        command.NewCancelReminderHandler(w.reminders, w.leads, now),
		},
		Queries:   app.Queries{GetLead: cmdquery.NewGetLeadHandler(w.leads)},
		LeadTeam:  teamOf{},        // every member exists and is active
		Directory: fakeDirectory{}, // an all-scope caller's target is one point lookup
	}
	return w
}

// useDirectory wires the member directory d the way the composition root does: into the
// Application AND into the assignment handler, which holds it from construction (W5 never skipped).
func (w *accessWorld) useDirectory(d fakeDirectory) {
	w.app.Directory = d
	w.app.Commands.AssignLead = command.NewAssignLeadHandler(w.leads, assignmenthistorytest.NewFakeRepository(), w.reminders, inlineUoW{}, d, time.Now,
		func() assignmenthistory.ID { return assignmenthistory.ID(uuid.NewString()) })
}

func (w *accessWorld) claims(membership string, perms ...string) *jwt.Claims {
	// crm.leads.read always: a write answers the lead body only to a caller who may GET it (ADR 0074).
	perms = append([]string{permission.IdentityPermissions.Crm.Leads.Read}, perms...)
	return &jwt.Claims{MembershipID: membership, TenantID: w.tenantID, TenantSlug: "acme", Permissions: perms}
}

func (w *accessWorld) lead(t *testing.T) *crmlead.CrmLead {
	t.Helper()
	l, err := w.leads.GetByID(t.Context(), tenancy.ID(w.tenantID), crmlead.ID(w.leadID))
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func (w *accessWorld) reminder(t *testing.T) *reminder.Reminder {
	t.Helper()
	r, err := w.reminders.GetByID(t.Context(), tenancy.ID(w.tenantID), reminder.ID(w.remID))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// accessRoute is one single-lead (or by-reminder) route plus a probe of whether
// it changed anything.
type accessRoute struct {
	name    string
	handler func(w *accessWorld) http.Handler
	body    string
	pathKey string // "leadId" or "reminderId"
	okCode  int
	changed func(t *testing.T, w *accessWorld) bool
}

func accessRoutes() []accessRoute {
	log := silentLog()
	return []accessRoute{
		{"get lead", func(w *accessWorld) http.Handler { return handleGetLead(log, w.app) }, "", "leadId", http.StatusOK,
			func(*testing.T, *accessWorld) bool { return false }},
		{"change stage", func(w *accessWorld) http.Handler { return handleChangeStage(log, w.app) }, `{"new_stage":"contacted","reason":"first call"}`, "leadId", http.StatusOK,
			func(t *testing.T, w *accessWorld) bool { return w.lead(t).Stage() != crmlead.StageNew }},
		{"change temperature", func(w *accessWorld) http.Handler { return handleChangeTemperature(log, w.app) }, `{"new_temperature":"hot"}`, "leadId", http.StatusOK,
			func(t *testing.T, w *accessWorld) bool { return w.lead(t).Temperature() == crmlead.TemperatureHot }},
		{"log call", func(w *accessWorld) http.Handler { return handleLogCall(log, w.app) }, `{"outcome":"connected","notes":"spoke"}`, "leadId", http.StatusCreated,
			func(*testing.T, *accessWorld) bool { return false }},
		{"convert", func(w *accessWorld) http.Handler { return handleConvertLead(log, w.app) }, ``, "leadId", http.StatusOK,
			func(t *testing.T, w *accessWorld) bool { return w.lead(t).Stage() == crmlead.StageConverted }},
		{"lose", func(w *accessWorld) http.Handler { return handleLoseLead(log, w.app) }, `{"reason_code":"competitor","reason":"not interested"}`, "leadId", http.StatusOK,
			func(t *testing.T, w *accessWorld) bool { return w.lead(t).Stage() == crmlead.StageLost }},
		{"assign", func(w *accessWorld) http.Handler { return handleAssignLead(log, w.app) }, `{"assignee_membership_id":"__OWNER__","reason":"rebalance"}`, "leadId", http.StatusOK,
			// an own-scope caller may only hand a lead to someone inside their scope (ADR 0076 W5, tested below), so
			// this route re-assigns to the owner: the scope and the no-change probe are what it pins
			func(t *testing.T, w *accessWorld) bool { return w.lead(t).AssigneeMembershipID() != w.owner }},
		{"create reminder", func(w *accessWorld) http.Handler { return handleCreateReminder(log, w.app) }, `{"assigned_to_membership_id":"__OTHER__","due_at":"2030-01-01T00:00:00Z"}`, "leadId", http.StatusCreated,
			func(*testing.T, *accessWorld) bool { return false }},
		{"mark reminder sent", func(w *accessWorld) http.Handler { return handleMarkReminderSent(log, w.app) }, ``, "reminderId", http.StatusNoContent,
			func(t *testing.T, w *accessWorld) bool { return w.reminder(t).State() == reminder.StateSent }},
		{"cancel reminder", func(w *accessWorld) http.Handler { return handleCancelReminder(log, w.app) }, `{"reason":"no longer needed"}`, "reminderId", http.StatusNoContent,
			func(t *testing.T, w *accessWorld) bool { return w.reminder(t).State() == reminder.StateCancelled }},
		// appended, not inserted: a test above addresses "mark reminder sent" by its index
		{"update profile", func(w *accessWorld) http.Handler { return handleUpdateLead(log, w.app) }, `{"city":"Ujjain"}`, "leadId", http.StatusOK,
			func(t *testing.T, w *accessWorld) bool { return w.lead(t).Profile().City == "Ujjain" }},
	}
}

func (rt accessRoute) call(t *testing.T, w *accessWorld, c *jwt.Claims) *httptest.ResponseRecorder {
	t.Helper()
	ctx := h8Ctx(t.Context(), c)
	body := strings.ReplaceAll(strings.ReplaceAll(rt.body, "__OTHER__", w.other), "__OWNER__", w.owner)
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/", strings.NewReader(body))
	id := w.leadID
	if rt.pathKey == "reminderId" {
		id = w.remID
	}
	r.SetPathValue(rt.pathKey, id)
	rec := httptest.NewRecorder()
	rt.handler(w).ServeHTTP(rec, r)
	return rec
}

func TestSingleLeadRoutes_AssigneeOnlyUnlessReadAllOrOperator(t *testing.T) {
	t.Parallel()
	readAll := permission.IdentityPermissions.Crm.Leads.ReadAll
	for _, rt := range accessRoutes() {
		t.Run(rt.name, func(t *testing.T) {
			t.Parallel()

			// A member who is not the assignee and lacks read_all: 404, nothing changed.
			w := newAccessWorld(t)
			rec := rt.call(t, w, w.claims(w.other))
			wantCode := errCodeLeadNotFound
			if rt.pathKey == "reminderId" {
				wantCode = errCodeReminderNotFound
			}
			if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"`+wantCode+`"`) {
				t.Errorf("non-assignee: %d %s, want 404 %s", rec.Code, rec.Body.String(), wantCode)
			}
			if rt.changed(t, w) {
				t.Error("non-assignee changed state")
			}

			// A caller whose membership claim is not an id is restricted to nothing.
			w = newAccessWorld(t)
			if rec := rt.call(t, w, w.claims("not-a-uuid")); rec.Code != http.StatusNotFound {
				t.Errorf("unusable membership claim: %d %s, want 404", rec.Code, rec.Body.String())
			}
			if rt.changed(t, w) {
				t.Error("caller without a membership changed state")
			}

			// The assignee (spelled in upper case in the claim) passes.
			w = newAccessWorld(t)
			if rec := rt.call(t, w, w.claims(strings.ToUpper(w.owner))); rec.Code != rt.okCode {
				t.Errorf("assignee: %d %s, want %d", rec.Code, rec.Body.String(), rt.okCode)
			}

			// read_all passes.
			w = newAccessWorld(t)
			if rec := rt.call(t, w, w.claims(w.other, readAll)); rec.Code != rt.okCode {
				t.Errorf("read_all: %d %s, want %d", rec.Code, rec.Body.String(), rt.okCode)
			}

			// Operator reach (platform.tenants.view on a platform-slug principal) passes.
			w = newAccessWorld(t)
			op := w.claims(w.other, permission.IdentityPermissions.Platform.TenantsView)
			op.IsPlatform, op.TenantSlug = true, authn.PlatformTenantSlug
			if !authn.CanActAcrossTenants(op) {
				t.Fatal("test operator claims do not give operator reach")
			}
			if rec := rt.call(t, w, op); rec.Code != rt.okCode {
				t.Errorf("operator: %d %s, want %d", rec.Code, rec.Body.String(), rt.okCode)
			}
		})
	}
}

// Review G4 M-11 (ADR 0076 W2): a reminder outside the caller's scope is 404 before the reason is
// looked at, as for Tasks; inside the scope a blank reason is 422 reason_required.
func TestCancelReminder_ScopeAnswersBeforeTheReason(t *testing.T) {
	t.Parallel()
	log := silentLog()
	cancel := func(w *accessWorld, c *jwt.Claims, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(h8Ctx(t.Context(), c), http.MethodPost, "/", strings.NewReader(body))
		r.SetPathValue("reminderId", w.remID)
		rec := httptest.NewRecorder()
		handleCancelReminder(log, w.app).ServeHTTP(rec, r)
		return rec
	}
	w := newAccessWorld(t)
	if rec := cancel(w, w.claims(w.other), `{"reason":"  "}`); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"`+errCodeReminderNotFound+`"`) {
		t.Errorf("out of scope with a blank reason: %d %s, want 404 reminder_not_found", rec.Code, rec.Body.String())
	}
	if rec := cancel(w, w.claims(w.owner), `{"reason":"  "}`); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `"`+errCodeReasonRequired+`"`) {
		t.Errorf("in scope with a blank reason: %d %s, want 422 reason_required", rec.Code, rec.Body.String())
	}
	if w.reminder(t).State() != reminder.StatePending {
		t.Error("a refused cancel changed the reminder")
	}
}

// A lead that does not exist and a lead the caller may not see answer the same
// way, so a lead id leaks nothing.
func TestSingleLeadRoutes_UnseenLeadLooksLikeMissingLead(t *testing.T) {
	t.Parallel()
	w := newAccessWorld(t)
	get := accessRoutes()[0]
	seen := get.call(t, w, w.claims(w.other))
	w.leadID = uuid.NewString()
	missing := get.call(t, w, w.claims(w.other))
	if seen.Code != missing.Code || seen.Body.String() != missing.Body.String() {
		t.Errorf("unseen lead %d %s differs from missing lead %d %s", seen.Code, seen.Body.String(), missing.Code, missing.Body.String())
	}
}

// The assign response echoes the canonical assignee id, not the spelling sent.
func TestAssignLead_ResponseEchoesCanonicalAssignee(t *testing.T) {
	t.Parallel()
	w := newAccessWorld(t)
	upper := strings.ToUpper(w.other)
	body := `{"assignee_membership_id":"` + upper + `","reason":"rebalance"}`
	r := httptest.NewRequestWithContext(h8Ctx(t.Context(), w.claims(w.owner, permission.IdentityPermissions.Crm.Leads.ReadAll)), http.MethodPost, "/", strings.NewReader(body))
	r.SetPathValue("leadId", w.leadID)
	rec := httptest.NewRecorder()
	handleAssignLead(silentLog(), w.app).ServeHTTP(rec, r)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"`+w.other+`"`) || strings.Contains(rec.Body.String(), upper) {
		t.Fatalf("assign: %d %s, want 200 echoing %s", rec.Code, rec.Body.String(), w.other)
	}
	if got := w.lead(t).AssigneeMembershipID(); got != w.other {
		t.Errorf("assignee reaching the command = %q, want canonical %q", got, w.other)
	}
}

// ADR 0076 V6: a reminder has no owner of its own, it is visible exactly when its lead is. A
// reminder still pointed at the previous assignee's chain is not readable by that chain once the
// lead has moved, and the lead's owner sees it whoever it reminds.
func TestReminders_FollowTheLeadsScopeNotTheRemindersAssignee(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) *accessWorld {
		w := newAccessWorld(t)
		// the lead stays with w.owner; the reminder points at w.other (the lead moved, the reminder not yet)
		err := w.reminders.UpdateByID(t.Context(), tenancy.ID(w.tenantID), reminder.ID(w.remID), func(r *reminder.Reminder) (bool, error) {
			return true, r.Reassign(w.other, w.owner, "handover", "", time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC))
		})
		if err != nil {
			t.Fatal(err)
		}
		w.reminders.LeadAssignee = func(id crmlead.ID) string {
			l, _ := w.leads.GetByID(t.Context(), tenancy.ID(w.tenantID), id)
			if l == nil {
				return ""
			}
			return l.AssigneeMembershipID()
		}
		w.app.Queries.ListFollowUps = querytest.FollowUps(w.reminders, pinnedFollowUpNow, nil)
		return w
	}
	t.Run("the reminded member outside the lead's scope", func(t *testing.T) {
		t.Parallel()
		w := setup(t)
		if rec := accessRoutes()[8].call(t, w, w.claims(w.other)); rec.Code != http.StatusNotFound { // mark reminder sent
			t.Errorf("mark sent by the reminded member: %d %s, want 404", rec.Code, rec.Body.String())
		}
		if w.reminder(t).State() != reminder.StatePending {
			t.Error("the reminder changed")
		}
		if got := listReminders(t, w, w.claims(w.other)); got != 0 {
			t.Errorf("the reminded member lists %d reminders, want 0", got)
		}
	})
	t.Run("the lead's owner", func(t *testing.T) {
		t.Parallel()
		w := setup(t)
		if got := listReminders(t, w, w.claims(w.owner)); got != 1 {
			t.Errorf("the lead's owner lists %d reminders, want 1", got)
		}
		if rec := accessRoutes()[8].call(t, w, w.claims(w.owner)); rec.Code != http.StatusNoContent {
			t.Errorf("mark sent by the lead's owner: %d %s, want 204", rec.Code, rec.Body.String())
		}
	})
}

func listReminders(t *testing.T, w *accessWorld, c *jwt.Claims) int {
	t.Helper()
	rec := httptest.NewRecorder()
	handleListReminders(silentLog(), w.app).ServeHTTP(rec, httptest.NewRequestWithContext(h8Ctx(t.Context(), c), http.MethodGet, "/api/v1/crm/reminders", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("list reminders: %d %s", rec.Code, rec.Body.String())
	}
	var page struct {
		Items []struct{} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	return len(page.Items)
}

// directoryTeam is a hierarchy reader with known members: Subtree answers the member itself
// with its status (nothing for an unknown id) followed by the reports listed under it.
type directoryTeam struct {
	active map[string]bool
	under  map[string][]string
}

func (d directoryTeam) Subtree(_ context.Context, _ tenancy.ID, id string) ([]hierarchy.Node, error) {
	act, known := d.active[id]
	if !known {
		return nil, nil
	}
	out := []hierarchy.Node{{ID: id, Left: !act}}
	for _, r := range d.under[id] {
		out = append(out, hierarchy.Node{ID: r, Left: !d.active[r], Depth: 1})
	}
	return out, nil
}

// ADR 0076 W5 + W2: a lead may only be handed to an active member inside the actor's scope (the
// actor and their team; anyone active for an all-scope actor). Everything else is one answer, 422
// assignee_not_eligible, and the lead stays put. A lead the caller cannot see is still 404 first.
func TestAssignLead_TargetMustBeActiveAndInScope(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions.Crm.Leads
	tests := []struct {
		name    string
		perms   []string
		target  string // "other" (the owner's active report), "inactive", "outsider" (active, outside the team) or "stranger" (not a member)
		want    int
		wantErr string
	}{
		{"own scope: another member is outside the scope", nil, "other", http.StatusUnprocessableEntity, "assignee_not_eligible"},
		{"team: an active report", []string{p.ReadTeam}, "other", http.StatusOK, ""},
		{"team: an inactive report", []string{p.ReadTeam}, "inactive", http.StatusUnprocessableEntity, "assignee_not_eligible"},
		{"team: an active member outside the team", []string{p.ReadTeam}, "outsider", http.StatusUnprocessableEntity, "assignee_not_eligible"},
		{"all: any active member", []string{p.ReadAll}, "outsider", http.StatusOK, ""},
		{"all: an inactive member", []string{p.ReadAll}, "inactive", http.StatusUnprocessableEntity, "assignee_not_eligible"},
		{"all: someone who is not a member of the company", []string{p.ReadAll}, "stranger", http.StatusUnprocessableEntity, "assignee_not_eligible"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newAccessWorld(t)
			ids := map[string]string{"other": w.other, "inactive": uuid.NewString(), "outsider": uuid.NewString(), "stranger": uuid.NewString()}
			w.app.LeadTeam = directoryTeam{
				active: map[string]bool{w.owner: true, w.other: true, ids["inactive"]: false, ids["outsider"]: true},
				under:  map[string][]string{w.owner: {w.other, ids["inactive"]}},
			}
			w.useDirectory(fakeDirectory{members: []string{w.owner, w.other, ids["inactive"], ids["outsider"]}, left: []string{ids["inactive"]}})
			target := ids[tc.target]
			body := `{"assignee_membership_id":"` + target + `","reason":"handover"}`
			r := httptest.NewRequestWithContext(h8Ctx(t.Context(), w.claims(w.owner, tc.perms...)), http.MethodPost, "/", strings.NewReader(body))
			r.SetPathValue("leadId", w.leadID)
			rec := httptest.NewRecorder()
			handleAssignLead(silentLog(), w.app).ServeHTTP(rec, r)
			if rec.Code != tc.want || (tc.wantErr != "" && !strings.Contains(rec.Body.String(), `"`+tc.wantErr+`"`)) {
				t.Fatalf("assign: %d %s, want %d %s", rec.Code, rec.Body.String(), tc.want, tc.wantErr)
			}
			if got, moved := w.lead(t).AssigneeMembershipID(), tc.want == http.StatusOK; (got == target) != moved {
				t.Errorf("lead assignee = %q after a %d answer", got, rec.Code)
			}
		})
	}
}

// Upper-case body ids reach the commands in canonical form.
func TestReminderCreate_BodyIDReachesTheCommandCanonical(t *testing.T) {
	t.Parallel()
	w := newAccessWorld(t)
	upper := strings.ToUpper(w.other)
	body := `{"assigned_to_membership_id":"` + upper + `","due_at":"2030-01-01T00:00:00Z"}`
	r := httptest.NewRequestWithContext(h8Ctx(t.Context(), w.claims(w.owner)), http.MethodPost, "/", strings.NewReader(body))
	r.SetPathValue("leadId", w.leadID)
	rec := httptest.NewRecorder()
	handleCreateReminder(silentLog(), w.app).ServeHTTP(rec, r)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create reminder: %d %s", rec.Code, rec.Body.String())
	}
	page, err := w.reminders.ListPagePending(t.Context(), tenancy.ID(w.tenantID), reminder.PendingFilter{AssigneeMembershipID: w.other}, pagination.Cursor{}, 10)
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("reminders assigned to the canonical id: %d (err %v), want 1", len(page.Items), err)
	}
}

// Fix wave 2 F3: a lost lead takes no reminder: 409 lead_terminal, nothing created; a converted lead does.
func TestCreateReminder_ALostLeadIsRefused409(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		end  func(l *crmlead.CrmLead, by string, at time.Time) error
		want int
	}{
		"lost": {func(l *crmlead.CrmLead, by string, at time.Time) error {
			return l.Lose(by, crmlead.LostOther, "gone", at)
		}, http.StatusConflict},
		"converted": {func(l *crmlead.CrmLead, by string, at time.Time) error { return l.Convert(by, at) }, http.StatusCreated},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newAccessWorld(t)
			if err := w.leads.UpdateByID(t.Context(), tenancy.ID(w.tenantID), crmlead.ID(w.leadID), func(l *crmlead.CrmLead) (bool, error) {
				return true, tc.end(l, w.owner, time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC))
			}); err != nil {
				t.Fatal(err)
			}
			rt := accessRoute{handler: func(w *accessWorld) http.Handler { return handleCreateReminder(silentLog(), w.app) }, body: `{"assigned_to_membership_id":"__OWNER__","due_at":"2030-01-01T00:00:00Z"}`, pathKey: "leadId"}
			rec := rt.call(t, w, w.claims(w.owner))
			if rec.Code != tc.want {
				t.Fatalf("%d %s, want %d", rec.Code, rec.Body.String(), tc.want)
			}
			if tc.want == http.StatusConflict && !strings.Contains(rec.Body.String(), `"`+errCodeLeadTerminal+`"`) {
				t.Errorf("body %s lacks %s", rec.Body.String(), errCodeLeadTerminal)
			}
		})
	}
}

// ADR 0074 for CRM: a lead write answers the body GET /crm/leads/{id} returns to
// that caller; a caller who may write but not read gets 204; a write whose
// follow-up read fails answers 204, never an error.

type readFailingLeads struct{ crmlead.Repository }

func (readFailingLeads) GetListed(_ context.Context, _ tenancy.ID, _ crmlead.ID) (crmlead.Listed, error) {
	return crmlead.Listed{}, errors.New("read side down")
}

func (readFailingLeads) GetByID(_ context.Context, _ tenancy.ID, _ crmlead.ID) (*crmlead.CrmLead, error) {
	return nil, errors.New("read side down")
}

func writeRoutes() []accessRoute {
	var out []accessRoute
	for _, rt := range accessRoutes() {
		switch rt.name {
		case "change stage", "change temperature", "convert", "lose", "update profile":
			out = append(out, rt)
		}
	}
	return out
}

func getLeadBody(t *testing.T, w *accessWorld, c *jwt.Claims) string {
	t.Helper()
	r := httptest.NewRequestWithContext(h8Ctx(t.Context(), c), http.MethodGet, "/", nil)
	r.SetPathValue("leadId", w.leadID)
	rec := httptest.NewRecorder()
	handleGetLead(silentLog(), w.app).ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET lead: %d %s", rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

func TestLeadWrites_AnswerTheGETBody(t *testing.T) {
	t.Parallel()
	for _, rt := range writeRoutes() {
		t.Run(rt.name, func(t *testing.T) {
			t.Parallel()
			w := newAccessWorld(t)
			c := w.claims(w.owner)
			rec := rt.call(t, w, c)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s: %d %s, want 200", rt.name, rec.Code, rec.Body.String())
			}
			if want := getLeadBody(t, w, c); rec.Body.String() != want {
				t.Errorf("%s body differs from GET\n got  %s\n want %s", rt.name, rec.Body.String(), want)
			}
		})
	}
}

func TestLeadWrites_WithoutReadPermission_Answer204AndStillCommit(t *testing.T) {
	t.Parallel()
	manage := permission.IdentityPermissions.Crm.Leads.Manage
	for _, rt := range writeRoutes() {
		t.Run(rt.name, func(t *testing.T) {
			t.Parallel()
			w := newAccessWorld(t)
			// the assignee holds manage but NOT read (claims() adds read, so build the claims by hand)
			c := &jwt.Claims{MembershipID: w.owner, TenantID: w.tenantID, TenantSlug: "acme", Permissions: []string{manage}}
			rec := rt.call(t, w, c)
			if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
				t.Fatalf("%s: %d %q, want 204 with no body", rt.name, rec.Code, rec.Body.String())
			}
			if !rt.changed(t, w) {
				t.Errorf("%s: the 204 write did not commit", rt.name)
			}
		})
	}
}

func TestLeadWrites_ReadFailingAfterCommit_Answer204(t *testing.T) {
	t.Parallel()
	for _, rt := range writeRoutes() {
		t.Run(rt.name, func(t *testing.T) {
			t.Parallel()
			w := newAccessWorld(t)
			w.app = app.Application{Commands: w.app.Commands, Queries: app.Queries{GetLead: cmdquery.NewGetLeadHandler(readFailingLeads{w.leads})}}
			rec := rt.call(t, w, w.claims(w.owner))
			if rec.Code != http.StatusNoContent || strings.TrimSpace(rec.Body.String()) != "" {
				t.Fatalf("%s: %d %q, want 204: the write committed, the read failed", rt.name, rec.Code, rec.Body.String())
			}
			if !rt.changed(t, w) {
				t.Errorf("%s: the write did not commit", rt.name)
			}
		})
	}
}
