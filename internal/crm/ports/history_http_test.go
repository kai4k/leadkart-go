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
