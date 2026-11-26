package ports

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
)

func bulkCall(t *testing.T, w *accessWorld, perms []string, body string) *httptest.ResponseRecorder {
	t.Helper()
	body = strings.ReplaceAll(strings.ReplaceAll(body, "__OWNER__", w.owner), "__OTHER__", w.other)
	body = strings.ReplaceAll(body, "__LEAD__", w.leadID)
	req := httptest.NewRequestWithContext(h8Ctx(t.Context(), w.claims(w.other, perms...)), http.MethodPost, "/api/v1/crm/leads/bulk-assign", strings.NewReader(body))
	rec := httptest.NewRecorder()
	handleBulkAssignLeads(silentLog(), w.app).ServeHTTP(rec, req)
	return rec
}

// ADR 0076 L6, W2, W5: the answer order is 400 (malformed), 403 (a source member outside the
// caller's scope), 422 (reason, target), then the per-lead result; a lead the caller cannot see is
// skipped as lead_not_found, never moved.
func TestHandleBulkAssignLeads_AnswersInOrder(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions.Crm.Leads
	tests := []struct {
		name     string
		perms    []string
		body     string
		want     int
		wantCode string
	}{
		{"not JSON", nil, `nope`, 400, "invalid_body"},
		{"target is not a uuid", nil, `{"to_assignee_membership_id":"x","reason":"r","lead_ids":["__LEAD__"]}`, 400, "invalid_membership_id"},
		{"a lead id is not a uuid", nil, `{"to_assignee_membership_id":"__OTHER__","reason":"r","lead_ids":["x"]}`, 400, "invalid_lead_id"},
		{"neither lead ids nor a source", nil, `{"to_assignee_membership_id":"__OTHER__","reason":"r"}`, 400, "invalid_selection"},
		{"both lead ids and a source", nil, `{"to_assignee_membership_id":"__OTHER__","reason":"r","lead_ids":["__LEAD__"],"from_assignee_membership_id":"__OWNER__"}`, 400, "invalid_selection"},
		{"a stage that does not exist", []string{p.ReadAll}, `{"to_assignee_membership_id":"__OTHER__","reason":"r","from_assignee_membership_id":"__OWNER__","stages":["won"]}`, 400, "invalid_stage"},
		{"a source member outside the scope", nil, `{"to_assignee_membership_id":"__OTHER__","reason":"r","from_assignee_membership_id":"__OWNER__"}`, 403, "forbidden"},
		{"no reason", []string{p.ReadAll}, `{"to_assignee_membership_id":"__OTHER__","reason":" ","lead_ids":["__LEAD__"]}`, 422, "reason_required"},
		{"a target outside the scope", nil, `{"to_assignee_membership_id":"__OWNER__","reason":"r","lead_ids":["__LEAD__"]}`, 422, "assignee_not_eligible"},
		// I-6: a reason the history cannot hold is a 422 with the single assignment's codes, not a 500
		{"a reason holding NUL", []string{p.ReadAll}, `{"to_assignee_membership_id":"__OTHER__","reason":"a\u0000b","lead_ids":["__LEAD__"]}`, 422, "reason_invalid_characters"},
		{"a reason over the limit", []string{p.ReadAll}, `{"to_assignee_membership_id":"__OTHER__","reason":"` + strings.Repeat("a", 1001) + `","lead_ids":["__LEAD__"]}`, 422, "reason_too_long"},
		// M-4: moving a member's leads to the same member
		{"source is the target", []string{p.ReadAll}, `{"to_assignee_membership_id":"__OWNER__","reason":"r","from_assignee_membership_id":"__OWNER__"}`, 422, "same_assignee"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newAccessWorld(t)
			rec := bulkCall(t, w, tc.perms, tc.body)
			if rec.Code != tc.want || !strings.Contains(rec.Body.String(), `"`+tc.wantCode+`"`) {
				t.Fatalf("%d %s, want %d %s", rec.Code, rec.Body.String(), tc.want, tc.wantCode)
			}
			if w.lead(t).AssigneeMembershipID() != w.owner {
				t.Error("a refused call moved the lead")
			}
		})
	}
}

func TestHandleBulkAssignLeads_MovesWhatTheCallerMayAndSkipsTheRest(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions.Crm.Leads
	w := newAccessWorld(t)
	missing := uuid.NewString()
	body := `{"to_assignee_membership_id":"__OTHER__","reason":"leaver","lead_ids":["__LEAD__","` + missing + `"]}`

	// the caller (w.other, own scope) cannot see the lead: it is skipped, with the unknown id, as lead_not_found
	rec := bulkCall(t, w, []string{p.ReadTeam}, body)
	var out BulkAssignLeadsResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if out.Assigned != 0 || len(out.Skipped) != 2 || out.Skipped[0].Code != "lead_not_found" || out.BatchID == "" {
		t.Fatalf("result %+v, want both skipped as lead_not_found", out)
	}
	if w.lead(t).AssigneeMembershipID() != w.owner {
		t.Fatal("a lead outside the scope moved")
	}

	// an all-scope caller moves it
	rec = bulkCall(t, w, []string{p.ReadAll}, body)
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil || out.Assigned != 1 || len(out.Skipped) != 1 {
		t.Fatalf("all scope: %d %s", rec.Code, rec.Body.String())
	}
	if w.lead(t).AssigneeMembershipID() != w.other {
		t.Fatalf("lead held by %s, want the target", w.lead(t).AssigneeMembershipID())
	}
}
