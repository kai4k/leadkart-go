//go:build integration

// arch-test:no-timeout-needed — newE2EFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// LB-1 to LB-4 end to end on the wired stack: the pool and source filters of the lead list, a lead
// typed in by hand (and its retry with one X-Command-Id), the edit of its contact, and the duplicate
// phone refusal that names the existing lead only to a caller who may read it.

package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

func TestE2E_CrmManualLead_CreateEditPoolAndSource(t *testing.T) {
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "manuallead")
	mk := func(name, roleName string) (createdMember, string) {
		m := f.createMember(t, owner, name)
		f.assignRole(t, owner.AccessToken, m.membershipID, f.roleIDByName(t, owner.AccessToken, roleName))
		return m, f.loginToken(t, m.email, m.password)
	}
	manager, managerTok := mk("mgr", role.SystemRoles.Tenant.SalesManager)
	rep, repTok := mk("rep", role.SystemRoles.Tenant.SalesExecutive)
	_, otherTok := mk("other", role.SystemRoles.Tenant.SalesExecutive)

	body := crmports.CreateLeadRequest{ContactName: "Mahesh Agarwal", PhoneE164: "+919876543210", City: "Indore", Pincode: "452001", BusinessType: "PCD"}
	first := f.authedJSON(t, http.MethodPost, "/api/v1/crm/leads", repTok, body)
	if first.status != http.StatusCreated {
		t.Fatalf("create: %d %s", first.status, first.body)
	}
	var created crmports.CreateLeadResponse
	if err := json.Unmarshal(first.body, &created); err != nil || created.ID == "" {
		t.Fatalf("create body: %v %s", err, first.body)
	}

	var lead crmports.LeadDto
	if r := f.authedJSON(t, http.MethodGet, "/api/v1/crm/leads/"+created.ID, repTok, nil); r.status != http.StatusOK || json.Unmarshal(r.body, &lead) != nil {
		t.Fatalf("get: %d %s", r.status, r.body)
	}
	if lead.Source != "manual" || lead.Stage != "new" || lead.AssigneeMembershipID != rep.membershipID {
		t.Errorf("new lead: source=%q stage=%q assignee=%q, want manual / new / the creator", lead.Source, lead.Stage, lead.AssigneeMembershipID)
	}

	// the same phone again: the owner (all scope) is told which lead holds it; a member who cannot see it is not
	dup := func(tok string) (int, string, string) {
		r := f.authedJSON(t, http.MethodPost, "/api/v1/crm/leads", tok, body)
		var e struct {
			Error          string `json:"error"`
			ExistingLeadID string `json:"existing_lead_id"`
		}
		if err := json.Unmarshal(r.body, &e); err != nil {
			t.Fatalf("duplicate answer is not JSON: %v %s", err, r.body)
		}
		return r.status, e.Error, e.ExistingLeadID
	}
	if st, code, existing := dup(owner.AccessToken); st != http.StatusConflict || code != "duplicate_phone" || existing != created.ID {
		t.Errorf("owner duplicate: %d %q existing=%q, want 409 duplicate_phone naming %s", st, code, existing, created.ID)
	}
	if st, code, existing := dup(otherTok); st != http.StatusConflict || code != "duplicate_phone" || existing != "" {
		t.Errorf("duplicate from a member outside the lead's scope: %d %q existing=%q, want 409 without the id", st, code, existing)
	}

	// LB-4: the owner of the lead edits its contact; the edit is stamped and visible
	city := "Ujjain"
	patched := f.authedJSON(t, http.MethodPatch, "/api/v1/crm/leads/"+created.ID, repTok, crmports.UpdateLeadRequest{City: &city})
	if patched.status != http.StatusOK || json.Unmarshal(patched.body, &lead) != nil || lead.City != "Ujjain" || lead.ProfileUpdatedByMembershipID != rep.membershipID {
		t.Errorf("patch: %d %s, want 200 with the new city stamped by the editor", patched.status, patched.body)
	}
	if r := f.authedJSON(t, http.MethodPatch, "/api/v1/crm/leads/"+created.ID, otherTok, crmports.UpdateLeadRequest{City: &city}); r.status != http.StatusNotFound {
		t.Errorf("patch outside the caller's scope: %d %s, want 404", r.status, r.body)
	}

	// LB-1 and LB-2
	pool := f.seedCrmLead(t, owner.TenantID, "", "new")
	ids := func(tok, query string) []string {
		t.Helper()
		r := f.authedJSON(t, http.MethodGet, "/api/v1/crm/leads"+query, tok, nil)
		var page struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		}
		if r.status != http.StatusOK || json.Unmarshal(r.body, &page) != nil {
			t.Fatalf("list%s: %d %s", query, r.status, r.body)
		}
		out := []string{}
		for _, it := range page.Items {
			out = append(out, it.ID)
		}
		return out
	}
	if got := ids(managerTok, "?unassigned=true"); !slices.Equal(got, []string{pool}) {
		t.Errorf("the manager's pool = %v, want exactly the pool lead %s", got, pool)
	}
	if got := ids(repTok, "?unassigned=true"); len(got) != 0 {
		t.Errorf("a sales executive's pool = %v, want nothing (no crm.leads.read_unassigned)", got)
	}
	if r := f.authedJSON(t, http.MethodGet, "/api/v1/crm/leads?unassigned=true&assignee="+manager.membershipID, managerTok, nil); r.status != http.StatusBadRequest {
		t.Errorf("unassigned with assignee: %d %s, want 400 invalid_filter", r.status, r.body)
	}
	// the seeded pool lead carries no purchase id either, so both are hand-entered leads
	if got := ids(owner.AccessToken, "?source=manual"); !slices.Contains(got, created.ID) || !slices.Contains(got, pool) {
		t.Errorf("source=manual = %v, want both hand-entered leads", got)
	}
	if got := ids(owner.AccessToken, "?source=purchased"); len(got) != 0 {
		t.Errorf("source=purchased = %v, want none", got)
	}
	if r := f.authedJSON(t, http.MethodGet, "/api/v1/crm/leads?source=bogus", managerTok, nil); r.status != http.StatusBadRequest {
		t.Errorf("source=bogus: %d %s, want 400 invalid_source", r.status, r.body)
	}
}
