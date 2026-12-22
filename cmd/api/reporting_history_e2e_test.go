//go:build integration

// arch-test:no-timeout-needed — newE2EFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// ADR 0076 L12 end to end: every manager change leaves one history row in the transaction of the
// change (set, replace, the first manager given at POST /users, each report of a transfer with
// one batch id and the reason); the history is readable with identity.users.view or by the member
// themself, also for a leaver; a refused create leaves nobody behind.

package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func TestE2E_ReportingHistory_EveryManagerChangeIsKept(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "rhist")
	roleID := func(name string) string { return f.roleIDByName(t, owner.AccessToken, name) }

	mgr := f.createMember(t, owner, "mgr")
	f.assignRole(t, owner.AccessToken, mgr.membershipID, roleID(role.SystemRoles.Tenant.SalesManager))
	mgr2 := f.createMember(t, owner, "mgrb")
	f.assignRole(t, owner.AccessToken, mgr2.membershipID, roleID(role.SystemRoles.Tenant.SalesManager))
	lead := f.createMember(t, owner, "lead")
	f.assignRole(t, owner.AccessToken, lead.membershipID, roleID(role.SystemRoles.Tenant.TeamLead))

	history := func(tok, id string) (ports.ListReportingHistoryResponse, httpResp) {
		t.Helper()
		r := f.authedJSON(t, http.MethodGet, "/api/v1/users/"+id+"/reporting-history", tok, nil)
		var out ports.ListReportingHistoryResponse
		if r.status == http.StatusOK && json.Unmarshal(r.body, &out) != nil {
			t.Fatalf("decode history: %s", r.body)
		}
		return out, r
	}

	// POST /users with a manager: created, placed, and the first row written
	email := "joiner-" + strings.ReplaceAll(time.Now().Format("150405.000"), ".", "") + "@e2e.test"
	cr := f.authedJSON(t, http.MethodPost, "/api/v1/users", owner.AccessToken, ports.CreateUserRequest{
		Email: email, Password: "Member-Pass-2026!joiner", FirstName: "Joiner", LastName: "Member",
		ManagerID: mgr.membershipID, ManagerReason: "joins the north team"})
	var created ports.CreateUserResponse
	if cr.status != http.StatusCreated || json.Unmarshal(cr.body, &created) != nil || created.ReportsTo != mgr.membershipID {
		t.Fatalf("create with a manager: %d %s, want 201 reporting to %s", cr.status, cr.body, mgr.membershipID)
	}
	h, r := history(owner.AccessToken, created.MembershipID)
	if r.status != http.StatusOK || len(h.Changes) != 1 {
		t.Fatalf("history after create: %d %s, want one row", r.status, r.body)
	}
	first := h.Changes[0]
	if first.PreviousManagerID != "" || first.ManagerID != mgr.membershipID || first.ChangedBy != owner.MembershipID || first.BySupport || first.Reason != "joins the north team" || first.ChangedAt.IsZero() {
		t.Errorf("first row = %+v, want none -> %s by %s", first, mgr.membershipID, owner.MembershipID)
	}

	// a refused manager creates nobody: the count of members does not move and the email stays free
	list := func() int {
		t.Helper()
		r := f.authedJSON(t, http.MethodGet, "/api/v1/users?status=all&page_size=200", owner.AccessToken, nil)
		var l ports.ListUsersResponse
		if r.status != http.StatusOK || json.Unmarshal(r.body, &l) != nil {
			t.Fatalf("list: %d %s", r.status, r.body)
		}
		return len(l.Users)
	}
	before := list()
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/users", owner.AccessToken, ports.CreateUserRequest{
		Email: "nobody-" + email, Password: "Member-Pass-2026!nobody", FirstName: "No", LastName: "Body", ManagerID: "00000000-0000-7000-8000-00000000dead"}); r.status != http.StatusUnprocessableEntity || errCodeOf(r) != "manager_not_eligible" {
		t.Errorf("unknown manager: %d %s, want 422 manager_not_eligible", r.status, r.body)
	}
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/users", owner.AccessToken, ports.CreateUserRequest{
		Email: "bad-" + email, Password: "Member-Pass-2026!bad", FirstName: "Bad", LastName: "Id", ManagerID: "nope"}); r.status != http.StatusBadRequest || errCodeOf(r) != "invalid_manager_id" {
		t.Errorf("bad manager id: %d %s, want 400 invalid_manager_id", r.status, r.body)
	}
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/users", owner.AccessToken, ports.CreateUserRequest{
		Email: "long-" + email, Password: "Member-Pass-2026!long", FirstName: "Long", LastName: "Reason", ManagerID: mgr.membershipID, ManagerReason: strings.Repeat("x", 501)}); r.status != http.StatusUnprocessableEntity || errCodeOf(r) != "manager_reason_too_long" {
		t.Errorf("long reason: %d %s, want 422 manager_reason_too_long", r.status, r.body)
	}
	if got := list(); got != before {
		t.Errorf("members after three refused creates = %d, want %d", got, before)
	}

	// PUT with and without a reason, then clear
	put := func(sub, manager, reason string) {
		t.Helper()
		if r := f.authedJSON(t, http.MethodPut, "/api/v1/users/"+sub+"/manager", owner.AccessToken, ports.AssignUserManagerRequest{ManagerID: manager, Reason: reason}); r.status != http.StatusOK {
			t.Fatalf("PUT manager: %d %s", r.status, r.body)
		}
	}
	put(created.MembershipID, mgr2.membershipID, "moved to the south team")
	if r := f.authedJSON(t, http.MethodPut, "/api/v1/users/"+created.MembershipID+"/manager", owner.AccessToken,
		ports.AssignUserManagerRequest{ManagerID: mgr.membershipID, Reason: strings.Repeat("x", 501)}); r.status != http.StatusUnprocessableEntity || errCodeOf(r) != "reason_too_long" {
		t.Errorf("long reason on PUT: %d %s, want 422 reason_too_long", r.status, r.body)
	}
	put(created.MembershipID, mgr2.membershipID, "again") // the same manager: no new row
	if r := f.authedJSON(t, http.MethodDelete, "/api/v1/users/"+created.MembershipID+"/manager", owner.AccessToken, nil); r.status != http.StatusOK {
		t.Fatalf("DELETE manager: %d %s", r.status, r.body)
	}
	h, _ = history(owner.AccessToken, created.MembershipID)
	if len(h.Changes) != 3 {
		t.Fatalf("history = %+v, want 3 rows (set, replace, clear; the repeat wrote none)", h.Changes)
	}
	if clear := h.Changes[0]; clear.PreviousManagerID != mgr2.membershipID || clear.ManagerID != "" {
		t.Errorf("newest row = %+v, want %s -> none", clear, mgr2.membershipID)
	}
	if rep := h.Changes[1]; rep.PreviousManagerID != mgr.membershipID || rep.ManagerID != mgr2.membershipID || rep.Reason != "moved to the south team" {
		t.Errorf("replace row = %+v", rep)
	}

	// paging: one row at a time walks all three, newest first
	var seen []string
	cursor := ""
	for range 5 {
		r := f.authedJSON(t, http.MethodGet, "/api/v1/users/"+created.MembershipID+"/reporting-history?page_size=1&cursor="+cursor, owner.AccessToken, nil)
		var p ports.ListReportingHistoryResponse
		if r.status != http.StatusOK || json.Unmarshal(r.body, &p) != nil || len(p.Changes) != 1 {
			t.Fatalf("page: %d %s", r.status, r.body)
		}
		seen = append(seen, p.Changes[0].ID)
		if !p.HasMore {
			break
		}
		cursor = p.NextCursor
	}
	if len(seen) != 3 || seen[0] != h.Changes[0].ID || seen[2] != h.Changes[2].ID {
		t.Errorf("paged ids %v, want %s .. %s newest first", seen, h.Changes[0].ID, h.Changes[2].ID)
	}

	// the bulk transfer: one row per moved report, one batch id, the call's reason; a leaver's history stays readable
	e1 := f.createMember(t, owner, "e1")
	e2 := f.createMember(t, owner, "e2")
	for _, e := range []createdMember{e1, e2} {
		f.assignRole(t, owner.AccessToken, e.membershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
		put(e.membershipID, lead.membershipID, "")
	}
	put(lead.membershipID, mgr.membershipID, "")
	// ADR 0077: a deactivation hands the reports on itself (absent a plan, to the team lead). The plan
	// here names a receiver exactly as senior as the reports (a Sales Executive), so both are skipped and
	// stay under the leaver for the bulk transfer below (the state a failed hand-over leaves).
	peer := f.createMember(t, owner, "peer")
	f.assignRole(t, owner.AccessToken, peer.membershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+lead.membershipID+"/departures", owner.AccessToken, ports.MarkUserLeftRequest{
		Reason: "left", Handover: &ports.HandoverRequestDto{ReportsToMembershipID: peer.membershipID},
	}); r.status != http.StatusOK {
		t.Fatalf("deactivate: %d %s", r.status, r.body)
	}
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+lead.membershipID+"/reports/transfer", owner.AccessToken,
		ports.TransferReportsRequest{Reason: strings.Repeat("x", 501)}); r.status != http.StatusUnprocessableEntity || errCodeOf(r) != "reason_too_long" {
		t.Errorf("long transfer reason: %d %s, want 422 reason_too_long", r.status, r.body)
	}
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+lead.membershipID+"/reports/transfer", owner.AccessToken,
		ports.TransferReportsRequest{ManagerID: mgr2.membershipID, Reason: "team lead left"}); r.status != http.StatusOK {
		t.Fatalf("transfer: %d %s", r.status, r.body)
	}
	var batch string
	for _, e := range []createdMember{e1, e2} {
		h, r := history(owner.AccessToken, e.membershipID)
		if r.status != http.StatusOK || len(h.Changes) != 2 {
			t.Fatalf("history of %s: %d %s, want 2 rows", e.membershipID, r.status, r.body)
		}
		row := h.Changes[0]
		if row.PreviousManagerID != lead.membershipID || row.ManagerID != mgr2.membershipID || row.Reason != "team lead left" || row.BatchID == "" || row.ChangedBy != owner.MembershipID {
			t.Errorf("transfer row of %s = %+v", e.membershipID, row)
		}
		if batch != "" && row.BatchID != batch {
			t.Errorf("the two reports carry batch %q and %q, want one batch", batch, row.BatchID)
		}
		batch = row.BatchID
	}
	if _, r := history(owner.AccessToken, lead.membershipID); r.status != http.StatusOK {
		t.Errorf("the leaver's own history: %d %s, want 200", r.status, r.body)
	}

	// who may read: the member themself; a member without identity.users.view and not them is refused; an unknown member is 404
	e1Tok := f.loginToken(t, e1.email, e1.password)
	if _, r := history(e1Tok, e1.membershipID); r.status != http.StatusOK {
		t.Errorf("a member reads their own history: %d %s, want 200", r.status, r.body)
	}
	if _, r := history(e1Tok, e2.membershipID); r.status != http.StatusForbidden {
		t.Errorf("a member reads a peer's history: %d %s, want 403", r.status, r.body)
	}
	if _, r := history(owner.AccessToken, "00000000-0000-7000-8000-00000000dead"); r.status != http.StatusNotFound || errCodeOf(r) != "user_not_found" {
		t.Errorf("unknown member: %d %s, want 404 user_not_found", r.status, r.body)
	}
	if _, r := history(owner.AccessToken, "not-a-uuid"); r.status != http.StatusBadRequest {
		t.Errorf("bad id: %d %s, want 400", r.status, r.body)
	}
}
