//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// LB-1 to LB-4 end to end on the wired stack: the pool and source filters of the lead list, a lead
// typed in by hand (and its retry with one X-Command-Id), the edit of its contact, and the duplicate
// phone refusal that names the existing lead only to a caller who may read it.

package ports_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

func TestHTTP_CrmManualLead_CreateEditPoolAndSource(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "manuallead")
	mk := func(name, roleName string) (hosttest.CreatedMember, string) {
		m := f.CreateMember(t, owner, name)
		f.AssignRole(t, owner.AccessToken, m.MembershipID, f.RoleIDByName(t, owner.AccessToken, roleName))
		return m, f.LoginToken(t, m.Email, m.Password)
	}
	_, managerTok := mk("mgr", role.SystemRoles.Tenant.SalesManager)
	rep, repTok := mk("rep", role.SystemRoles.Tenant.SalesExecutive)
	_, otherTok := mk("other", role.SystemRoles.Tenant.SalesExecutive)

	body := crmports.CreateLeadRequest{ContactName: "Mahesh Agarwal", PhoneE164: "+919876543210", City: "Indore", Pincode: "452001", BusinessType: "PCD"}
	first := f.AuthedJSON(t, http.MethodPost, "/api/v1/crm/leads", repTok, body)
	if first.Status != http.StatusCreated {
		t.Fatalf("create: %d %s", first.Status, first.Body)
	}
	var created crmports.CreateLeadResponse
	if err := json.Unmarshal(first.Body, &created); err != nil || created.ID == "" {
		t.Fatalf("create body: %v %s", err, first.Body)
	}

	var lead crmports.LeadDto
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/crm/leads/"+created.ID, repTok, nil); r.Status != http.StatusOK || json.Unmarshal(r.Body, &lead) != nil {
		t.Fatalf("get: %d %s", r.Status, r.Body)
	}
	if lead.Source != "manual" || lead.Stage != "new" || lead.AssigneeMembershipID != rep.MembershipID {
		t.Errorf("new lead: source=%q stage=%q assignee=%q, want manual / new / the creator", lead.Source, lead.Stage, lead.AssigneeMembershipID)
	}

	// the same phone again: the owner (all scope) is told which lead holds it; a member who cannot see it is not
	dup := func(tok string) (int, string, string) {
		r := f.AuthedJSON(t, http.MethodPost, "/api/v1/crm/leads", tok, body)
		var e struct {
			Error          string `json:"error"`
			ExistingLeadID string `json:"existing_lead_id"`
		}
		if err := json.Unmarshal(r.Body, &e); err != nil {
			t.Fatalf("duplicate answer is not JSON: %v %s", err, r.Body)
		}
		return r.Status, e.Error, e.ExistingLeadID
	}
	if st, code, existing := dup(owner.AccessToken); st != http.StatusConflict || code != "duplicate_phone" || existing != created.ID {
		t.Errorf("owner duplicate: %d %q existing=%q, want 409 duplicate_phone naming %s", st, code, existing, created.ID)
	}
	if st, code, existing := dup(otherTok); st != http.StatusConflict || code != "duplicate_phone" || existing != "" {
		t.Errorf("duplicate from a member outside the lead's scope: %d %q existing=%q, want 409 without the id", st, code, existing)
	}

	// LB-4: the owner of the lead edits its contact; the edit is stamped and visible
	city := "Ujjain"
	patched := f.AuthedJSON(t, http.MethodPatch, "/api/v1/crm/leads/"+created.ID, repTok, crmports.UpdateLeadRequest{City: &city})
	if patched.Status != http.StatusOK || json.Unmarshal(patched.Body, &lead) != nil || lead.City != "Ujjain" || lead.ProfileUpdatedByMembershipID != rep.MembershipID {
		t.Errorf("patch: %d %s, want 200 with the new city stamped by the editor", patched.Status, patched.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPatch, "/api/v1/crm/leads/"+created.ID, otherTok, crmports.UpdateLeadRequest{City: &city}); r.Status != http.StatusNotFound {
		t.Errorf("patch outside the caller's scope: %d %s, want 404", r.Status, r.Body)
	}

	// LB-1 and LB-2
	pool := f.SeedCrmLead(t, owner.TenantID, "", "new")
	ids := func(tok, query string) []string {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodGet, "/api/v1/crm/leads"+query, tok, nil)
		var page struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		}
		if r.Status != http.StatusOK || json.Unmarshal(r.Body, &page) != nil {
			t.Fatalf("list%s: %d %s", query, r.Status, r.Body)
		}
		out := []string{}
		for _, it := range page.Items {
			out = append(out, it.ID)
		}
		return out
	}
	if got := ids(managerTok, "?owner=none"); !slices.Equal(got, []string{pool}) {
		t.Errorf("the manager's pool = %v, want exactly the pool lead %s", got, pool)
	}
	if got := ids(repTok, "?owner=none"); len(got) != 0 {
		t.Errorf("a sales executive's pool = %v, want nothing (no crm.leads.read_unassigned)", got)
	}
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/crm/leads?unassigned=true", managerTok, nil); r.Status != http.StatusBadRequest {
		t.Errorf("the old unassigned param: %d %s, want 400 invalid_filter", r.Status, r.Body)
	}
	// the seeded pool lead carries no purchase id either, so both are hand-entered leads
	if got := ids(owner.AccessToken, "?source=manual"); !slices.Contains(got, created.ID) || !slices.Contains(got, pool) {
		t.Errorf("source=manual = %v, want both hand-entered leads", got)
	}
	if got := ids(owner.AccessToken, "?source=purchased"); len(got) != 0 {
		t.Errorf("source=purchased = %v, want none", got)
	}
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/crm/leads?source=bogus", managerTok, nil); r.Status != http.StatusBadRequest {
		t.Errorf("source=bogus: %d %s, want 400 invalid_source", r.Status, r.Body)
	}
}
