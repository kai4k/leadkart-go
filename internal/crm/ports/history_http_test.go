package ports

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	cmdquery "github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory/assignmenthistorytest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/calllog"
	"github.com/leadkart/leadkart-go/internal/crm/domain/calllog/calllogtest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// ADR 0076 section 5.3: GET /crm/leads/{id}/assignments and /calls follow the lead's scope (a lead
// outside it is a 404 exactly like a missing one) and show what every member did on it, the
// members who have left included.

func historyWorld(t *testing.T) (*accessWorld, string) {
	t.Helper()
	w := newAccessWorld(t)
	leaver := uuid.NewString()
	now := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	history := assignmenthistorytest.NewFakeRepository()
	calls := calllogtest.NewFakeRepository()
	e, err := assignmenthistory.New(assignmenthistory.ID(uuid.NewString()), tenant.ID(w.tenantID), crmlead.ID(w.leadID), leaver, w.owner, w.owner, "leaver", now, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := history.Add(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	c, err := calllog.New(calllog.ID(uuid.NewString()), tenant.ID(w.tenantID), crmlead.ID(w.leadID), calllog.OutcomeConnected, "spoke", leaver, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := calls.Add(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	w.app.Queries.ListAssignmentHistory = cmdquery.NewListAssignmentHistoryHandler(history)
	w.app.Queries.ListCallLogs = cmdquery.NewListCallLogsHandler(calls)
	return w, leaver
}

func (w *accessWorld) get(t *testing.T, h http.Handler, member, target string, perms ...string) *httptest.ResponseRecorder {
	t.Helper()
	ctx := tenancy.WithID(authn.WithClaims(t.Context(), w.claims(member, perms...)), tenancy.ID(w.tenantID))
	r := httptest.NewRequestWithContext(ctx, http.MethodGet, target, http.NoBody)
	r.SetPathValue("leadId", w.leadID)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

// I-3 (ADR 0076 W7): when the lead moves, its pending reminders follow, and every follow is a row
// anyone who may see the lead can read: from whom to whom, who moved it, why, in which batch.
func TestLeadReminderAssignments_ReadsTheTrailOfEveryReminderMove(t *testing.T) {
	t.Parallel()
	w := newAccessWorld(t)
	w.app.Queries.ListReminderAssignments = cmdquery.NewListReminderAssignmentsHandler(w.reminders)

	// the lead moves from the owner to "other": the owner's pending reminder follows it
	r := httptest.NewRequestWithContext(h8Ctx(t.Context(), w.claims(w.owner, permission.IdentityPermissions.Crm.Leads.ReadAll)), http.MethodPost, "/",
		strings.NewReader(`{"assignee_membership_id":"`+w.other+`","reason":"leaver"}`))
	r.SetPathValue("leadId", w.leadID)
	if rec := httptest.NewRecorder(); func() int { handleAssignLead(silentLog(), w.app).ServeHTTP(rec, r); return rec.Code }() != http.StatusOK {
		t.Fatal("assign the lead")
	}

	readAll := permission.IdentityPermissions.Crm.Leads.ReadAll
	h := handleListLeadReminderAssignments(silentLog(), w.app)
	rec := w.get(t, h, w.other, "/", readAll)
	var got ListLeadReminderAssignmentsResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil || len(got.Items) != 1 {
		t.Fatalf("reminder moves: %d %s, want one row", rec.Code, rec.Body.String())
	}
	row := got.Items[0]
	if row.ReminderID != w.remID || row.PreviousAssignee != w.owner || row.Assignee != w.other || row.AssignedBy != w.owner || row.Reason != "leaver" {
		t.Errorf("row %+v", row)
	}
	// the lead's scope decides: outside it the answer is 404, like the lead itself
	w2 := newAccessWorld(t)
	w2.app.Queries.ListReminderAssignments = cmdquery.NewListReminderAssignmentsHandler(w2.reminders)
	if rec := w2.get(t, handleListLeadReminderAssignments(silentLog(), w2.app), w2.other, "/"); rec.Code != http.StatusNotFound {
		t.Errorf("a member outside the lead's scope: %d, want 404", rec.Code)
	}
}

// GET /crm/leads/{id}/closed-reminders: the lead page's closed (sent or cancelled) reminders follow
// the lead's scope like the other history reads, never list a pending one, and refuse a bad page size.
func TestLeadClosedReminders_FollowTheLeadsScopeAndListOnlyClosedOnes(t *testing.T) {
	t.Parallel()
	w := newAccessWorld(t)
	w.app.Queries.ListClosedLeadReminders = cmdquery.NewListClosedLeadRemindersHandler(w.reminders)
	h := handleListLeadClosedReminders(silentLog(), w.app)

	// the seeded reminder is pending: nothing is closed yet
	var got ListRemindersResponse
	rec := w.get(t, h, w.owner, "/")
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil || len(got.Items) != 0 {
		t.Fatalf("a pending reminder is not closed: %d %s", rec.Code, rec.Body.String())
	}
	cancel := httptest.NewRequestWithContext(h8Ctx(t.Context(), w.claims(w.owner)), http.MethodPost, "/", strings.NewReader(`{"reason":"called already"}`))
	cancel.SetPathValue("reminderId", w.remID)
	if crec := httptest.NewRecorder(); func() int { handleCancelReminder(silentLog(), w.app).ServeHTTP(crec, cancel); return crec.Code }() >= 300 {
		t.Fatal("cancel the reminder")
	}
	rec = w.get(t, h, w.owner, "/")
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil || len(got.Items) != 1 ||
		got.Items[0].ID != w.remID || got.Items[0].State != "cancelled" || got.Items[0].CancelReason != "called already" {
		t.Fatalf("closed reminders: %d %s, want the cancelled one", rec.Code, rec.Body.String())
	}
	// the lead's scope decides: outside it the answer is 404 like the lead itself
	if rec := w.get(t, h, w.other, "/"); rec.Code != http.StatusNotFound {
		t.Errorf("a member outside the lead's scope: %d, want 404", rec.Code)
	}
	if rec := w.get(t, h, w.other, "/", permission.IdentityPermissions.Crm.Leads.ReadAll); rec.Code != http.StatusOK {
		t.Errorf("read_all: %d, want 200", rec.Code)
	}
	for _, bad := range []string{"?page_size=0", "?cursor=!!!"} {
		if rec := w.get(t, h, w.owner, "/"+bad); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", bad, rec.Code)
		}
	}
}

func TestLeadHistoryReads_FollowTheLeadsScope(t *testing.T) {
	t.Parallel()
	w, leaver := historyWorld(t)
	readAll := permission.IdentityPermissions.Crm.Leads.ReadAll
	routes := map[string]http.Handler{
		"assignments": handleListLeadAssignments(silentLog(), w.app),
		"calls":       handleListLeadCalls(silentLog(), w.app),
	}
	for name, h := range routes {
		if rec := w.get(t, h, w.other, "/"); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"lead_not_found"`) {
			t.Errorf("%s: a member outside the lead's scope: %d %s, want 404 lead_not_found", name, rec.Code, rec.Body.String())
		}
		if rec := w.get(t, h, w.owner, "/"); rec.Code != http.StatusOK {
			t.Errorf("%s: the holder: %d, want 200", name, rec.Code)
		}
		if rec := w.get(t, h, w.other, "/", readAll); rec.Code != http.StatusOK {
			t.Errorf("%s: read_all: %d, want 200", name, rec.Code)
		}
		if rec := w.get(t, h, w.owner, "/?cursor=!!!"); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: a bad cursor: %d, want 400", name, rec.Code)
		}
		// M-6: a page_size that is not a positive integer is refused, not silently ignored
		for _, bad := range []string{"abc", "0", "-3"} {
			if rec := w.get(t, h, w.owner, "/?page_size="+bad); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"invalid_page_size"`) {
				t.Errorf("%s: page_size=%s: %d %s, want 400 invalid_page_size", name, bad, rec.Code, rec.Body.String())
			}
		}
	}

	// the rows name the member who has left (they are not filtered by who is active now)
	var asg ListLeadAssignmentsResponse
	rec := w.get(t, routes["assignments"], w.owner, "/")
	if err := json.Unmarshal(rec.Body.Bytes(), &asg); err != nil || len(asg.Items) != 1 || asg.Items[0].PreviousAssignee != leaver || asg.Items[0].AssignedBy != w.owner || asg.Items[0].Reason != "leaver" {
		t.Fatalf("assignments %s (%v)", rec.Body.String(), err)
	}
	var calls ListLeadCallsResponse
	rec = w.get(t, routes["calls"], w.owner, "/")
	if err := json.Unmarshal(rec.Body.Bytes(), &calls); err != nil || len(calls.Items) != 1 || calls.Items[0].LoggedBy != leaver || calls.Items[0].Outcome != "connected" {
		t.Fatalf("calls %s (%v)", rec.Body.String(), err)
	}
}
