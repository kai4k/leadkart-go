//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// ADR 0076 L12 end to end: every manager change leaves one history row in the transaction of the
// change (set, replace, the first manager given at POST /users, each report of a transfer with
// one batch id and the reason); the history is readable with identity.users.view or by the member
// themself, also for a leaver; a refused create leaves nobody behind.

package ports_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func TestHTTP_ReportingHistory_EveryManagerChangeIsKept(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "rhist")
	roleID := func(name string) string { return f.RoleIDByName(t, owner.AccessToken, name) }

	mgr := f.CreateMember(t, owner, "mgr")
	f.AssignRole(t, owner.AccessToken, mgr.MembershipID, roleID(role.SystemRoles.Tenant.SalesManager))
	mgr2 := f.CreateMember(t, owner, "mgrb")
	f.AssignRole(t, owner.AccessToken, mgr2.MembershipID, roleID(role.SystemRoles.Tenant.SalesManager))
	lead := f.CreateMember(t, owner, "lead")
	f.AssignRole(t, owner.AccessToken, lead.MembershipID, roleID(role.SystemRoles.Tenant.TeamLead))

	history := func(tok, id string) (ports.ListReportingHistoryResponse, hosttest.HttpResp) {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodGet, "/api/v1/users/"+id+"/reporting-history", tok, nil)
		var out ports.ListReportingHistoryResponse
		if r.Status == http.StatusOK && json.Unmarshal(r.Body, &out) != nil {
			t.Fatalf("decode history: %s", r.Body)
		}
		return out, r
	}

	// POST /users with a manager: created, placed, and the first row written
	email := "joiner-" + strings.ReplaceAll(time.Now().Format("150405.000"), ".", "") + "@http.test"
	cr := f.AuthedJSON(t, http.MethodPost, "/api/v1/users", owner.AccessToken, ports.CreateUserRequest{
		Email: email, Password: "Member-Pass-2026!joiner", FirstName: "Joiner", LastName: "Member",
		ManagerID: mgr.MembershipID, ManagerReason: "joins the north team"})
	var created ports.CreateUserResponse
	if cr.Status != http.StatusCreated || json.Unmarshal(cr.Body, &created) != nil || created.ReportsTo != mgr.MembershipID {
		t.Fatalf("create with a manager: %d %s, want 201 reporting to %s", cr.Status, cr.Body, mgr.MembershipID)
	}
	h, r := history(owner.AccessToken, created.MembershipID)
	if r.Status != http.StatusOK || len(h.Changes) != 1 {
		t.Fatalf("history after create: %d %s, want one row", r.Status, r.Body)
	}
	first := h.Changes[0]
	if first.PreviousManagerID != "" || first.ManagerID != mgr.MembershipID || first.ChangedBy != owner.MembershipID || first.BySupport || first.Reason != "joins the north team" || first.ChangedAt.IsZero() {
		t.Errorf("first row = %+v, want none -> %s by %s", first, mgr.MembershipID, owner.MembershipID)
	}

	// a refused manager creates nobody: the count of members does not move and the email stays free
	list := func() int {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodGet, "/api/v1/users?status=all&page_size=200", owner.AccessToken, nil)
		var l ports.ListUsersResponse
		if r.Status != http.StatusOK || json.Unmarshal(r.Body, &l) != nil {
			t.Fatalf("list: %d %s", r.Status, r.Body)
		}
		return len(l.Users)
	}
	before := list()
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users", owner.AccessToken, ports.CreateUserRequest{
		Email: "nobody-" + email, Password: "Member-Pass-2026!nobody", FirstName: "No", LastName: "Body", ManagerID: "00000000-0000-7000-8000-00000000dead"}); r.Status != http.StatusUnprocessableEntity || hosttest.ErrCodeOf(r) != "manager_not_eligible" {
		t.Errorf("unknown manager: %d %s, want 422 manager_not_eligible", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users", owner.AccessToken, ports.CreateUserRequest{
		Email: "bad-" + email, Password: "Member-Pass-2026!bad", FirstName: "Bad", LastName: "Id", ManagerID: "nope"}); r.Status != http.StatusBadRequest || hosttest.ErrCodeOf(r) != "invalid_manager_id" {
		t.Errorf("bad manager id: %d %s, want 400 invalid_manager_id", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users", owner.AccessToken, ports.CreateUserRequest{
		Email: "long-" + email, Password: "Member-Pass-2026!long", FirstName: "Long", LastName: "Reason", ManagerID: mgr.MembershipID, ManagerReason: strings.Repeat("x", 501)}); r.Status != http.StatusUnprocessableEntity || hosttest.ErrCodeOf(r) != "manager_reason_too_long" {
		t.Errorf("long reason: %d %s, want 422 manager_reason_too_long", r.Status, r.Body)
	}
	if got := list(); got != before {
		t.Errorf("members after three refused creates = %d, want %d", got, before)
	}

	// PUT with and without a reason, then clear
	put := func(sub, manager, reason string) {
		t.Helper()
		if r := f.AuthedJSON(t, http.MethodPut, "/api/v1/users/"+sub+"/manager", owner.AccessToken, ports.AssignUserManagerRequest{ManagerID: manager, Reason: reason}); r.Status != http.StatusOK {
			t.Fatalf("PUT manager: %d %s", r.Status, r.Body)
		}
	}
	put(created.MembershipID, mgr2.MembershipID, "moved to the south team")
	if r := f.AuthedJSON(t, http.MethodPut, "/api/v1/users/"+created.MembershipID+"/manager", owner.AccessToken,
		ports.AssignUserManagerRequest{ManagerID: mgr.MembershipID, Reason: strings.Repeat("x", 501)}); r.Status != http.StatusUnprocessableEntity || hosttest.ErrCodeOf(r) != "reason_too_long" {
		t.Errorf("long reason on PUT: %d %s, want 422 reason_too_long", r.Status, r.Body)
	}
	put(created.MembershipID, mgr2.MembershipID, "again") // the same manager: no new row
	if r := f.AuthedJSON(t, http.MethodDelete, "/api/v1/users/"+created.MembershipID+"/manager", owner.AccessToken, nil); r.Status != http.StatusOK {
		t.Fatalf("DELETE manager: %d %s", r.Status, r.Body)
	}
	h, _ = history(owner.AccessToken, created.MembershipID)
	if len(h.Changes) != 3 {
		t.Fatalf("history = %+v, want 3 rows (set, replace, clear; the repeat wrote none)", h.Changes)
	}
	if clear := h.Changes[0]; clear.PreviousManagerID != mgr2.MembershipID || clear.ManagerID != "" {
		t.Errorf("newest row = %+v, want %s -> none", clear, mgr2.MembershipID)
	}
	if rep := h.Changes[1]; rep.PreviousManagerID != mgr.MembershipID || rep.ManagerID != mgr2.MembershipID || rep.Reason != "moved to the south team" {
		t.Errorf("replace row = %+v", rep)
	}

	// paging: one row at a time walks all three, newest first
	var seen []string
	cursor := ""
	for range 5 {
		r := f.AuthedJSON(t, http.MethodGet, "/api/v1/users/"+created.MembershipID+"/reporting-history?page_size=1&cursor="+cursor, owner.AccessToken, nil)
		var p ports.ListReportingHistoryResponse
		if r.Status != http.StatusOK || json.Unmarshal(r.Body, &p) != nil || len(p.Changes) != 1 {
			t.Fatalf("page: %d %s", r.Status, r.Body)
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
	e1 := f.CreateMember(t, owner, "e1")
	e2 := f.CreateMember(t, owner, "e2")
	for _, e := range []hosttest.CreatedMember{e1, e2} {
		f.AssignRole(t, owner.AccessToken, e.MembershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
		put(e.MembershipID, lead.MembershipID, "")
	}
	put(lead.MembershipID, mgr.MembershipID, "")
	// ADR 0077: a deactivation hands the reports on itself (absent a plan, to the team lead). The plan
	// here names a receiver exactly as senior as the reports (a Sales Executive), so both are skipped and
	// stay under the leaver for the bulk transfer below (the state a failed hand-over leaves).
	peer := f.CreateMember(t, owner, "peer")
	f.AssignRole(t, owner.AccessToken, peer.MembershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+lead.MembershipID+"/departures", owner.AccessToken, ports.MarkUserLeftRequest{
		Reason: "left", Handover: &ports.HandoverRequestDto{ReportsToMembershipID: peer.MembershipID},
	}); r.Status != http.StatusOK {
		t.Fatalf("deactivate: %d %s", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+lead.MembershipID+"/reports/transfer", owner.AccessToken,
		ports.TransferReportsRequest{Reason: strings.Repeat("x", 501)}); r.Status != http.StatusUnprocessableEntity || hosttest.ErrCodeOf(r) != "reason_too_long" {
		t.Errorf("long transfer reason: %d %s, want 422 reason_too_long", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+lead.MembershipID+"/reports/transfer", owner.AccessToken,
		ports.TransferReportsRequest{ManagerID: mgr2.MembershipID, Reason: "team lead left"}); r.Status != http.StatusOK {
		t.Fatalf("transfer: %d %s", r.Status, r.Body)
	}
	var batch string
	for _, e := range []hosttest.CreatedMember{e1, e2} {
		h, r := history(owner.AccessToken, e.MembershipID)
		if r.Status != http.StatusOK || len(h.Changes) != 2 {
			t.Fatalf("history of %s: %d %s, want 2 rows", e.MembershipID, r.Status, r.Body)
		}
		row := h.Changes[0]
		if row.PreviousManagerID != lead.MembershipID || row.ManagerID != mgr2.MembershipID || row.Reason != "team lead left" || row.BatchID == "" || row.ChangedBy != owner.MembershipID {
			t.Errorf("transfer row of %s = %+v", e.MembershipID, row)
		}
		if batch != "" && row.BatchID != batch {
			t.Errorf("the two reports carry batch %q and %q, want one batch", batch, row.BatchID)
		}
		batch = row.BatchID
	}
	if _, r := history(owner.AccessToken, lead.MembershipID); r.Status != http.StatusOK {
		t.Errorf("the leaver's own history: %d %s, want 200", r.Status, r.Body)
	}

	// who may read: the member themself; a member without identity.users.view and not them is refused; an unknown member is 404
	e1Tok := f.LoginToken(t, e1.Email, e1.Password)
	if _, r := history(e1Tok, e1.MembershipID); r.Status != http.StatusOK {
		t.Errorf("a member reads their own history: %d %s, want 200", r.Status, r.Body)
	}
	if _, r := history(e1Tok, e2.MembershipID); r.Status != http.StatusForbidden {
		t.Errorf("a member reads a peer's history: %d %s, want 403", r.Status, r.Body)
	}
	if _, r := history(owner.AccessToken, "00000000-0000-7000-8000-00000000dead"); r.Status != http.StatusNotFound || hosttest.ErrCodeOf(r) != "user_not_found" {
		t.Errorf("unknown member: %d %s, want 404 user_not_found", r.Status, r.Body)
	}
	if _, r := history(owner.AccessToken, "not-a-uuid"); r.Status != http.StatusBadRequest {
		t.Errorf("bad id: %d %s, want 400", r.Status, r.Body)
	}
}
