//go:build integration

// arch-test:no-timeout-needed — newE2EChainFixtureOf → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

package main

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
)

// Bulk stage, temperature and reminders on the wired stack: leads in scope change, an unseen lead and a converted
// one are skipped by name, a rep's scope holds, the same X-Command-Id replays the stored answer and changes
// nothing twice, 201 leads is too_many_leads, and a reminder lands for the lead's owner (the caller when it has
// none).
func TestE2E_BulkLeadChanges_ScopeSkipsReplayAndLimit(t *testing.T) {
	t.Parallel()
	f, _ := newE2EChainFixtureOf(t, nil, func(pool *pgxpool.Pool, _ identityWiring) (crmapp.Application, ordersapp.Application, []serverOption) {
		return wireCrm(depsOf(pool, time.Now)), wireOrders(depsOf(pool, nil)), nil
	})
	owner := f.registerAndLogin(t, "bulkleads")
	rep := f.createMember(t, owner, "bulkrep")
	f.assignRole(t, owner.AccessToken, rep.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	repTok := f.loginToken(t, rep.email, rep.password)

	mine1 := f.seedCrmLead(t, owner.TenantID, rep.membershipID, "new")
	mine2 := f.seedCrmLead(t, owner.TenantID, rep.membershipID, "new")
	pool := f.seedCrmLead(t, owner.TenantID, "", "new")
	converted := f.seedCrmLead(t, owner.TenantID, rep.membershipID, "converted")
	elsewhere := f.seedCrmLead(t, owner.TenantID, owner.MembershipID, "new")
	send := func(path, tok string, body any, cmd string) httpResp {
		t.Helper()
		h := map[string]string{"X-Forwarded-For": "198.51.100.93"}
		if cmd != "" {
			h["X-Command-Id"] = cmd
		}
		return f.doWithHeaders(t, http.MethodPost, path, tok, body, h)
	}
	answer := func(r httpResp) crmports.BulkChangeResponse {
		t.Helper()
		if r.status != http.StatusOK {
			t.Fatalf("answer = %d %s", r.status, r.body)
		}
		var out crmports.BulkChangeResponse
		if err := json.Unmarshal(r.body, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	skips := func(out crmports.BulkChangeResponse) map[string]string {
		m := map[string]string{}
		for _, s := range out.Skipped {
			m[s.LeadID] = s.Code
		}
		return m
	}
	stageOf := func(id string) string {
		t.Helper()
		r := f.do(t, http.MethodGet, "/api/v1/crm/leads/"+id, owner.AccessToken, nil)
		var l struct {
			Stage       string `json:"stage"`
			Temperature string `json:"temperature"`
		}
		if r.status != http.StatusOK || json.Unmarshal(r.body, &l) != nil {
			t.Fatalf("read lead = %d %s", r.status, r.body)
		}
		return l.Stage + "/" + l.Temperature
	}

	// the rep moves their leads; the converted one, a stranger's and an unknown id are skipped by name
	cmd := uuid.NewString()
	body := map[string]any{"lead_ids": []string{mine1, mine2, converted, elsewhere, uuid.NewString()}, "stage": "contacted"}
	first := send("/api/v1/crm/leads/stage-changes", repTok, body, cmd)
	out := answer(first)
	sk := skips(out)
	if out.Changed != 2 || len(out.Skipped) != 3 || sk[converted] != "lead_terminal" || sk[elsewhere] != "lead_not_found" || out.BatchID == "" {
		t.Fatalf("stage-changes answer %+v", out)
	}
	if got := stageOf(mine1); got != "contacted/warm" {
		t.Fatalf("lead stage/temperature = %s", got)
	}
	if got := stageOf(elsewhere); got != "new/warm" {
		t.Fatalf("a lead outside the scope = %s, want untouched", got)
	}
	if again := send("/api/v1/crm/leads/stage-changes", repTok, body, cmd); again.header.Get("X-Idempotent-Replay") != "true" || string(again.body) != string(first.body) {
		t.Fatalf("replay = %d replay=%q", again.status, again.header.Get("X-Idempotent-Replay"))
	}

	// lost needs its reason; with it the lead is lost
	if r := send("/api/v1/crm/leads/stage-changes", repTok, map[string]any{"lead_ids": []string{mine2}, "stage": "lost"}, uuid.NewString()); r.status != http.StatusUnprocessableEntity || errCodeOf(r) != "reason_required" {
		t.Fatalf("lost without a reason = %d %s", r.status, r.body)
	}
	if out := answer(send("/api/v1/crm/leads/stage-changes", repTok, map[string]any{"lead_ids": []string{mine2}, "stage": "lost", "lost_reason": "bought elsewhere"}, uuid.NewString())); out.Changed != 1 {
		t.Fatalf("lost answer %+v", out)
	}
	if got := stageOf(mine2); got != "lost/warm" {
		t.Fatalf("lost lead = %s", got)
	}

	// temperature: the owner reaches every lead; the lost one is terminal
	out = answer(send("/api/v1/crm/leads/temperature-changes", owner.AccessToken, map[string]any{"lead_ids": []string{mine1, mine2, elsewhere}, "temperature": "hot"}, uuid.NewString()))
	if sk := skips(out); out.Changed != 2 || sk[mine2] != "lead_terminal" {
		t.Fatalf("temperature-changes answer %+v", out)
	}
	if got := stageOf(elsewhere); got != "new/hot" {
		t.Fatalf("temperature = %s", got)
	}

	// reminders: for the lead's owner, the caller when it has none, none for a lost lead
	due := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
	out = answer(send("/api/v1/crm/leads/reminder-additions", owner.AccessToken, map[string]any{"lead_ids": []string{mine1, pool, mine2}, "due_at": due, "notes": "call back"}, uuid.NewString()))
	if sk := skips(out); out.Changed != 2 || sk[mine2] != "lead_terminal" {
		t.Fatalf("reminder-additions answer %+v", out)
	}
	rem := f.do(t, http.MethodGet, "/api/v1/crm/reminders?page_size=100", owner.AccessToken, nil)
	var reminders struct {
		Items []struct {
			LeadID     string `json:"lead_id"`
			AssignedTo string `json:"assigned_to_membership_id"`
		} `json:"items"`
	}
	if rem.status != http.StatusOK || json.Unmarshal(rem.body, &reminders) != nil {
		t.Fatalf("reminders = %d %s", rem.status, rem.body)
	}
	seen := 0
	for _, it := range reminders.Items {
		switch it.LeadID {
		case mine1:
			seen++
			if it.AssignedTo != rep.membershipID {
				t.Errorf("the owned lead's reminder is for %s, want the rep", it.AssignedTo)
			}
		case pool:
			seen++
			if it.AssignedTo != owner.MembershipID {
				t.Errorf("the unowned lead's reminder is for %s, want the caller", it.AssignedTo)
			}
		}
	}

	if seen != 2 {
		t.Fatalf("found %d of the 2 reminders", seen)
	}

	// 201 distinct leads are too_many_leads; 0 leads and a bad id are refused
	many := make([]string, 201)
	for i := range many {
		many[i] = uuid.NewString()
	}
	for name, c := range map[string]struct {
		body any
		want int
		code string
	}{
		"201 leads":   {map[string]any{"lead_ids": many, "temperature": "hot"}, http.StatusBadRequest, "too_many_leads"},
		"no leads":    {map[string]any{"lead_ids": []string{}, "temperature": "hot"}, http.StatusBadRequest, "invalid_selection"},
		"a bad id":    {map[string]any{"lead_ids": []string{"nope"}, "temperature": "hot"}, http.StatusBadRequest, "invalid_lead_id"},
		"bad heat":    {map[string]any{"lead_ids": []string{mine1}, "temperature": "lukewarm"}, http.StatusBadRequest, "invalid_temperature"},
		"not JSON":    {"{", http.StatusBadRequest, ""},
		"unknown key": {map[string]any{"lead_ids": []string{mine1}, "temperature": "hot", "extra": 1}, http.StatusOK, ""},
	} {
		if r := send("/api/v1/crm/leads/temperature-changes", owner.AccessToken, c.body, uuid.NewString()); r.status != c.want || (c.code != "" && errCodeOf(r) != c.code) {
			t.Errorf("%s: %d %s, want %d %s", name, r.status, r.body, c.want, c.code)
		}
	}

	// a reminder call names its command id (each reminder's id is derived from it); a lead already hot is unchanged
	if r := send("/api/v1/crm/leads/reminder-additions", owner.AccessToken, map[string]any{"lead_ids": []string{mine1}, "due_at": due}, ""); r.status != http.StatusBadRequest || errCodeOf(r) != "command_id_required" {
		t.Errorf("no command id: %d %s", r.status, r.body)
	}
	if out := answer(send("/api/v1/crm/leads/temperature-changes", owner.AccessToken, map[string]any{"lead_ids": []string{mine1}, "temperature": "hot"}, uuid.NewString())); out.Changed != 0 || skips(out)[mine1] != "unchanged" {
		t.Errorf("a lead already hot: %+v", out)
	}
}
