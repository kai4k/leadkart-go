package ports

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead/crmleadtest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
)

// bulkChangeCall posts body to one of the three bulk change handlers as a caller who reads and manages every
// lead; commandID "" sends no X-Command-Id.
func bulkChangeCall(t *testing.T, w *accessWorld, which, body, commandID string) *httptest.ResponseRecorder {
	t.Helper()
	p := permission.IdentityPermissions.Crm.Leads
	now := func() time.Time { return time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC) }
	w.app.Commands.BulkChangeStage = command.NewBulkChangeStageHandler(command.NewChangeLeadStageHandler(w.leads, now), command.NewLoseLeadHandler(w.leads, now), command.NewConvertLeadHandler(w.leads, now), uuid.NewString)
	w.app.Commands.BulkChangeTemperature = command.NewBulkChangeTemperatureHandler(command.NewChangeLeadTemperatureHandler(w.leads, now), uuid.NewString)
	w.app.Commands.BulkAddReminders = command.NewBulkAddReminderHandler(command.NewCreateReminderHandler(w.leads, w.reminders, crmleadtest.InlineTenantUoW{}, now, func() reminder.ID { return reminder.ID(uuid.NewString()) }))
	body = strings.ReplaceAll(body, "__LEAD__", w.leadID)
	req := httptest.NewRequestWithContext(h8Ctx(t.Context(), w.claims(w.owner, p.ReadAll, p.Manage)), http.MethodPost, "/api/v1/crm/leads/"+which, strings.NewReader(body))
	if commandID != "" {
		req.Header.Set("X-Command-Id", commandID)
	}
	rec := httptest.NewRecorder()
	switch which {
	case "stage-changes":
		handleBulkChangeStage(silentLog(), w.app).ServeHTTP(rec, req)
	case "temperature-changes":
		handleBulkChangeTemperature(silentLog(), w.app).ServeHTTP(rec, req)
	default:
		handleBulkAddReminders(silentLog(), w.app).ServeHTTP(rec, req)
	}
	return rec
}

func TestBulkChangeRoutes_RefuseAMalformedCallBeforeAnyLead(t *testing.T) {
	t.Parallel()
	const cmd = "01923400-0000-7000-8000-0000000000c1"
	due := `"due_at":"2026-12-20T10:00:00Z"`
	tests := []struct {
		name, route, body, commandID string
		want                         int
		wantCode                     string
	}{
		{"stage: not JSON", "stage-changes", `nope`, "", 400, "invalid_body"},
		{"stage: no leads", "stage-changes", `{"lead_ids":[],"stage":"contacted"}`, "", 400, "invalid_selection"},
		{"stage: a lead id is not a UUID", "stage-changes", `{"lead_ids":["x"],"stage":"contacted"}`, "", 400, "invalid_lead_id"},
		{"stage: unknown stage", "stage-changes", `{"lead_ids":["__LEAD__"],"stage":"won"}`, "", 400, "invalid_stage"},
		{"stage: lost without a reason", "stage-changes", `{"lead_ids":["__LEAD__"],"stage":"lost"}`, "", 422, "reason_required"},
		{"temperature: not JSON", "temperature-changes", `nope`, "", 400, "invalid_body"},
		{"temperature: no leads", "temperature-changes", `{"temperature":"hot"}`, "", 400, "invalid_selection"},
		{"temperature: a lead id is not a UUID", "temperature-changes", `{"lead_ids":["x"],"temperature":"hot"}`, "", 400, "invalid_lead_id"},
		{"temperature: unknown temperature", "temperature-changes", `{"lead_ids":["__LEAD__"],"temperature":"lukewarm"}`, "", 400, "invalid_temperature"},
		{"reminders: no leads", "reminder-additions", `{` + due + `}`, cmd, 400, "invalid_selection"},
		{"reminders: a lead id is not a UUID", "reminder-additions", `{"lead_ids":["x"],` + due + `}`, cmd, 400, "invalid_lead_id"},
		{"reminders: no due_at", "reminder-additions", `{"lead_ids":["__LEAD__"]}`, cmd, 422, "invalid_due_at"},
		{"reminders: no X-Command-Id", "reminder-additions", `{"lead_ids":["__LEAD__"],` + due + `}`, "", 400, "command_id_required"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newAccessWorld(t)
			rec := bulkChangeCall(t, w, tc.route, tc.body, tc.commandID)
			if rec.Code != tc.want || !strings.Contains(rec.Body.String(), `"`+tc.wantCode+`"`) {
				t.Fatalf("%d %s, want %d %s", rec.Code, rec.Body.String(), tc.want, tc.wantCode)
			}
			if len(w.reminders.ByID) != 1 { // the seeded one
				t.Errorf("a refused call added a reminder")
			}
		})
	}
}

// The limit is 200 distinct leads: 201 is 400 too_many_leads, 200 is a call, and a lead named twice counts once.
func TestBulkChangeRoutes_TheLimitCountsDistinctLeads(t *testing.T) {
	t.Parallel()
	ids := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = "01923400-0000-7000-8000-" + strconv.Itoa(100000000000+i)
		}
		return out
	}
	body := func(l []string) string {
		b, _ := json.Marshal(map[string]any{"lead_ids": l, "temperature": "hot"})
		return string(b)
	}
	w := newAccessWorld(t)
	if rec := bulkChangeCall(t, w, "temperature-changes", body(ids(201)), ""); rec.Code != 400 || !strings.Contains(rec.Body.String(), `"too_many_leads"`) {
		t.Fatalf("201: %d %s", rec.Code, rec.Body.String())
	}
	if rec := bulkChangeCall(t, w, "temperature-changes", body(ids(200)), ""); rec.Code != 200 {
		t.Fatalf("200: %d %s", rec.Code, rec.Body.String())
	}
	twice := append(ids(200), ids(200)...) // 400 names, 200 leads
	if rec := bulkChangeCall(t, w, "temperature-changes", body(twice), ""); rec.Code != 200 {
		t.Fatalf("200 distinct named twice: %d %s", rec.Code, rec.Body.String())
	}
}

func TestBulkChangeRoutes_AnswerTheCallsResult(t *testing.T) {
	t.Parallel()
	w := newAccessWorld(t)
	var out BulkChangeResponse
	rec := bulkChangeCall(t, w, "temperature-changes", `{"lead_ids":["__LEAD__"],"temperature":"hot"}`, "")
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil || out.Changed != 1 || out.BatchID == "" {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	rec = bulkChangeCall(t, w, "temperature-changes", `{"lead_ids":["__LEAD__"],"temperature":"hot"}`, "")
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil || out.Changed != 0 || len(out.Skipped) != 1 || out.Skipped[0].Code != "unchanged" {
		t.Fatalf("the repeat: %d %s", rec.Code, rec.Body.String())
	}
	rec = bulkChangeCall(t, w, "reminder-additions", `{"lead_ids":["__LEAD__"],"due_at":"2026-12-20T10:00:00Z"}`, "01923400-0000-7000-8000-0000000000c1")
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil || out.Changed != 1 || out.BatchID != "01923400-0000-7000-8000-0000000000c1" {
		t.Fatalf("reminders: %d %s", rec.Code, rec.Body.String())
	}
}

// The command id is read as a UUID, so the same call retried with its id in another case adds nothing twice.
func TestBulkReminders_ARetryWithAnotherCaseOfTheCommandIDAddsNothingTwice(t *testing.T) {
	t.Parallel()
	w := newAccessWorld(t)
	body := `{"lead_ids":["__LEAD__"],"due_at":"2026-12-20T10:00:00Z"}`
	const lower = "01923400-0000-7000-8000-00000000abcd"
	if rec := bulkChangeCall(t, w, "reminder-additions", body, lower); rec.Code != 200 {
		t.Fatalf("first: %d %s", rec.Code, rec.Body.String())
	}
	rec := bulkChangeCall(t, w, "reminder-additions", body, strings.ToUpper(lower))
	if rec.Code != 200 || len(w.reminders.ByID) != 2 { // the seeded reminder and the call's one
		t.Fatalf("retry: %d %s, %d reminders, want 2", rec.Code, rec.Body.String(), len(w.reminders.ByID))
	}
	if rec := bulkChangeCall(t, w, "reminder-additions", body, "not-a-uuid"); rec.Code != 400 || !strings.Contains(rec.Body.String(), `"command_id_required"`) {
		t.Fatalf("not a uuid: %d %s", rec.Code, rec.Body.String())
	}
}
