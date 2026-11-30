//go:build integration

// arch-test:no-timeout-needed — newE2EFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// Sales targets over HTTP: who may set whose target, the tree the board shows each caller, the
// versions, the lock on a past month, the save across months, the answer of a write (the board
// of the months saved, or 204), the credit of an order to the customer's rep, and the Home's
// "targets to set".

package main

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// targetsClient wraps the three target routes for one fixture.
type targetsClient struct {
	f e2eFixture
	t *testing.T
}

func (c targetsClient) put(tok, period string, body ordersports.SetSalesTargetsRequest) (int, ordersports.SalesTargetsResponse, string) {
	c.t.Helper()
	r := c.f.authedJSON(c.t, http.MethodPut, "/api/v1/sales-targets/"+period, tok, body)
	var out ordersports.SalesTargetsResponse
	if r.status == http.StatusOK && json.Unmarshal(r.body, &out) != nil {
		c.t.Fatalf("decode board: %s", r.body)
	}
	return r.status, out, string(r.body)
}

func (c targetsClient) putMonths(tok string, body ordersports.SetSalesTargetMonthsRequest) (int, ordersports.SalesTargetsResponse, string) {
	c.t.Helper()
	r := c.f.authedJSON(c.t, http.MethodPut, "/api/v1/sales-targets", tok, body)
	var out ordersports.SalesTargetsResponse
	if r.status == http.StatusOK && json.Unmarshal(r.body, &out) != nil {
		c.t.Fatalf("decode board: %s", r.body)
	}
	return r.status, out, string(r.body)
}

func (c targetsClient) get(tok, query string) (int, ordersports.SalesTargetsResponse) {
	c.t.Helper()
	r := c.f.authedJSON(c.t, http.MethodGet, "/api/v1/sales-targets"+query, tok, nil)
	var out ordersports.SalesTargetsResponse
	if r.status == http.StatusOK && json.Unmarshal(r.body, &out) != nil {
		c.t.Fatalf("decode board: %s", r.body)
	}
	return r.status, out
}

func one(member string, value int64, version int) ordersports.SetSalesTargetsRequest {
	return ordersports.SetSalesTargetsRequest{Plans: []ordersports.SetSalesTargetPlan{{MembershipID: member, ValuePaise: &value, ExpectedVersion: version}}}
}

func nodesByID(b ordersports.SalesTargetsResponse) map[string]ordersports.SalesTargetNodeDto {
	out := map[string]ordersports.SalesTargetNodeDto{}
	for _, n := range b.Nodes {
		out[n.MembershipID] = n
	}
	return out
}

func TestE2E_SalesTargets_TheTreeTheVersionsAndTheRules(t *testing.T) {
	now := time.Date(2026, 11, 15, 8, 0, 0, 0, time.UTC)
	f := newE2EFixtureAt(t, func() time.Time { return now })
	c := targetsClient{f: f, t: t}
	owner := f.registerAndLogin(t, "targets")
	roleID := func(name string) string { return f.roleIDByName(t, owner.AccessToken, name) }

	manager := f.createMember(t, owner, "manager")
	f.assignRole(t, owner.AccessToken, manager.membershipID, roleID(role.SystemRoles.Tenant.SalesManager))
	rep := f.createMember(t, owner, "rep")
	f.assignRole(t, owner.AccessToken, rep.membershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
	peer := f.createMember(t, owner, "peer")
	f.assignRole(t, owner.AccessToken, peer.membershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
	if r := f.authedJSON(t, http.MethodPut, "/api/v1/users/"+rep.membershipID+"/manager", owner.AccessToken,
		ports.AssignUserManagerRequest{ManagerID: manager.membershipID}); r.status != http.StatusOK {
		t.Fatalf("rep -> manager: %d %s", r.status, r.body)
	}
	managerTok := f.loginToken(t, manager.email, manager.password)
	repTok := f.loginToken(t, rep.email, rep.password)

	// the manager sets their rep's November target; the answer is the board of that month
	status, board, body := c.put(managerTok, "2026-11", one(rep.membershipID, 650000, 0))
	// the board names the company's business month and day (the read's clock is the server's)
	if status != http.StatusOK || board.Basis != "billed" || len(board.CurrentPeriod) != len("2026-11") || board.CurrentDay < 1 {
		t.Fatalf("manager sets the rep's target: %d %s", status, body)
	}
	byID := nodesByID(board)
	if len(board.Nodes) != 2 || board.Nodes[0].MembershipID != manager.membershipID || board.Nodes[1].Depth != 1 {
		t.Fatalf("the manager's tree is the manager, then the rep: %s", body)
	}
	if n := byID[rep.membershipID]; n.TargetPaise == nil || *n.TargetPaise != 650000 || n.Version != 1 || !n.CanSet {
		t.Errorf("rep node = %+v", n)
	}
	if n := byID[manager.membershipID]; n.TeamTargetPaise == nil || *n.TeamTargetPaise != 650000 || n.TargetPaise != nil || n.CanSet {
		t.Errorf("the manager's team target is the sum of the reports, and never their own to set: %+v", n)
	}

	// never your own (403), never outside your team (404, as an unknown member)
	if s, _, b := c.put(managerTok, "2026-11", one(manager.membershipID, 1, 0)); s != http.StatusForbidden {
		t.Errorf("own target: %d %s, want 403", s, b)
	}
	r := f.authedJSON(t, http.MethodPut, "/api/v1/sales-targets/2026-11", managerTok, one(peer.membershipID, 1, 0))
	var refusal struct {
		Error        string `json:"error"`
		MembershipID string `json:"membership_id"`
	}
	if r.status != http.StatusNotFound || json.Unmarshal(r.body, &refusal) != nil || refusal.Error != "member_not_found" || refusal.MembershipID != peer.membershipID {
		t.Errorf("outside the team: %d %s, want 404 member_not_found naming the member", r.status, r.body)
	}
	// a rep holds no targets.manage
	if s, _, b := c.put(repTok, "2026-11", one(rep.membershipID, 9, 0)); s != http.StatusForbidden {
		t.Errorf("rep sets targets: %d %s, want 403", s, b)
	}

	// a stale version is a conflict that names the member, the month and the stored version
	r = f.authedJSON(t, http.MethodPut, "/api/v1/sales-targets/2026-11", managerTok, one(rep.membershipID, 700000, 0))
	var conflict struct {
		Error          string `json:"error"`
		MembershipID   string `json:"membership_id"`
		Period         string `json:"period"`
		CurrentVersion int    `json:"current_version"`
	}
	if r.status != http.StatusConflict || json.Unmarshal(r.body, &conflict) != nil || conflict.Error != "target_version_conflict" ||
		conflict.MembershipID != rep.membershipID || conflict.Period != "2026-11" || conflict.CurrentVersion != 1 {
		t.Errorf("stale version: %d %s", r.status, r.body)
	}

	// a past month is locked for a manager; the owner needs a reason (spaces are none)
	if s, _, b := c.put(managerTok, "2026-10", one(rep.membershipID, 1, 0)); s != http.StatusUnprocessableEntity {
		t.Errorf("past month, manager: %d %s, want 422 period_locked", s, b)
	}
	if s, _, b := c.put(owner.AccessToken, "2026-10", ordersports.SetSalesTargetsRequest{Reason: "   ", Plans: one(rep.membershipID, 1, 0).Plans}); s != http.StatusUnprocessableEntity {
		t.Errorf("past month, owner without a reason: %d %s, want 422 reason_required", s, b)
	}
	if s, _, b := c.put(owner.AccessToken, "2026-10", ordersports.SetSalesTargetsRequest{Reason: "October correction", Plans: one(rep.membershipID, 500000, 0).Plans}); s != http.StatusOK {
		t.Errorf("past month, owner with a reason: %d %s, want 200", s, b)
	}

	// who sees what: the rep sees their own node only, the owner everyone, a range sums its months
	if s, b := c.get(repTok, "?from=2026-11&to=2026-11"); s != http.StatusOK || len(b.Nodes) != 1 || b.Nodes[0].MembershipID != rep.membershipID || b.Nodes[0].CanSet {
		t.Errorf("rep's board: %d %+v", s, b.Nodes)
	}
	if _, b := c.get(managerTok, ""); b.MayEditPast {
		t.Error("a manager may not reopen a past month")
	}
	if s, b := c.get(owner.AccessToken, "?from=2026-10&to=2026-11"); s != http.StatusOK || len(b.Nodes) < 3 || !b.MayEditPast {
		t.Errorf("owner's board: %d %+v", s, b.Nodes)
	} else if n := nodesByID(b)[rep.membershipID]; n.TargetPaise == nil || *n.TargetPaise != 1150000 {
		t.Errorf("a range adds its months: %+v", n)
	}
	// no range is the company's current month
	if s, b := c.get(repTok, ""); s != http.StatusOK || b.From != "2026-11" || b.To != "2026-11" {
		t.Errorf("no range: %d %+v", s, b)
	}
	if s, _ := c.get(repTok, "?from=2026-11"); s != http.StatusBadRequest {
		t.Errorf("half a range: %d, want 400", s)
	}
	if s, _ := c.get(repTok, "?from=2026-13&to=2026-14"); s != http.StatusBadRequest {
		t.Errorf("bad period: %d, want 400", s)
	}

	// clearing keeps the plan; the history keeps every version
	if s, _, b := c.put(managerTok, "2026-11", ordersports.SetSalesTargetsRequest{Plans: []ordersports.SetSalesTargetPlan{{MembershipID: rep.membershipID, ExpectedVersion: 1}}}); s != http.StatusOK {
		t.Fatalf("clear: %d %s", s, b)
	}
	hr := f.authedJSON(t, http.MethodGet, "/api/v1/sales-targets/"+rep.membershipID+"/2026-11/history", managerTok, nil)
	var hist ordersports.SalesTargetHistoryResponse
	if hr.status != http.StatusOK || json.Unmarshal(hr.body, &hist) != nil || len(hist.Versions) != 2 || hist.Versions[0].ValuePaise != nil || hist.Versions[1].ValuePaise == nil {
		t.Errorf("history: %d %s", hr.status, hr.body)
	}
	if r := f.authedJSON(t, http.MethodGet, "/api/v1/sales-targets/"+peer.membershipID+"/2026-11/history", managerTok, nil); r.status != http.StatusNotFound {
		t.Errorf("a member outside the scope: %d, want 404", r.status)
	}
}

// Review TGR-I1: who may set a target is the reach, never the read scope. A custom role that reads
// every order (read_all) and holds orders.targets.manage sets the members under its holder and
// nobody else: not the owner, not a manager above or beside them (404). The Administrator tier
// sets anyone it outranks, never the owner; nobody sets their own.
func TestE2E_SalesTargets_WhoMaySet_FollowsTheTreeAndTheRank(t *testing.T) {
	now := time.Date(2026, 11, 15, 8, 0, 0, 0, time.UTC)
	f := newE2EFixtureAt(t, func() time.Time { return now })
	c := targetsClient{f: f, t: t}
	owner := f.registerAndLogin(t, "reach")
	roleID := func(name string) string { return f.roleIDByName(t, owner.AccessToken, name) }
	p := permission.IdentityPermissions

	admin := f.createMember(t, owner, "admin")
	f.assignRole(t, owner.AccessToken, admin.membershipID, roleID(role.SystemRoles.Tenant.Administrator))
	manager := f.createMember(t, owner, "manager")
	f.assignRole(t, owner.AccessToken, manager.membershipID, roleID(role.SystemRoles.Tenant.SalesManager))
	accounts := f.createMember(t, owner, "accounts")
	custom := f.customRole(t, owner.AccessToken, "Accounts plus targets", 20)
	for _, perm := range []string{p.Orders.Orders.Read, p.Orders.Orders.ReadAll, p.Orders.Targets.Manage} {
		if r := f.grantRolePerm(t, owner.AccessToken, custom, perm); r.status != http.StatusOK {
			t.Fatalf("grant %s: %d %s", perm, r.status, r.body)
		}
	}
	f.assignRole(t, owner.AccessToken, accounts.membershipID, custom)
	clerk := f.createMember(t, owner, "clerk") // reports to the accounts holder
	f.assignRole(t, owner.AccessToken, clerk.membershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
	f.setManager(t, owner.AccessToken, clerk.membershipID, accounts.membershipID)
	rep := f.createMember(t, owner, "rep") // reports to the manager
	f.assignRole(t, owner.AccessToken, rep.membershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
	f.setManager(t, owner.AccessToken, rep.membershipID, manager.membershipID)
	accountsTok := f.loginToken(t, accounts.email, accounts.password)
	adminTok := f.loginToken(t, admin.email, admin.password)

	for _, tc := range []struct {
		who, tok, target string
		want             int
	}{
		{"read_all + manage: the owner", accountsTok, owner.MembershipID, http.StatusNotFound},
		{"read_all + manage: a manager beside them", accountsTok, manager.membershipID, http.StatusNotFound},
		{"read_all + manage: a rep under another manager", accountsTok, rep.membershipID, http.StatusNotFound},
		{"read_all + manage: their own report", accountsTok, clerk.membershipID, http.StatusOK},
		{"read_all + manage: themself", accountsTok, accounts.membershipID, http.StatusForbidden},
		{"administrator: a manager", adminTok, manager.membershipID, http.StatusOK},
		{"administrator: a rep", adminTok, rep.membershipID, http.StatusOK},
		{"administrator: the owner above them", adminTok, owner.MembershipID, http.StatusNotFound},
		{"administrator: themself", adminTok, admin.membershipID, http.StatusForbidden},
		{"owner: the administrator", owner.AccessToken, admin.membershipID, http.StatusOK},
		{"owner: themself", owner.AccessToken, owner.MembershipID, http.StatusForbidden},
	} {
		if s, _, b := c.put(tc.tok, "2026-12", one(tc.target, 100000, 0)); s != tc.want {
			t.Errorf("%s: %d %s, want %d", tc.who, s, b, tc.want)
		}
	}

	// the board shows the accounts holder every order (read_all) but offers only their report
	_, board := c.get(accountsTok, "?from=2026-12&to=2026-12")
	for _, n := range board.Nodes {
		if n.CanSet != (n.MembershipID == clerk.membershipID) {
			t.Errorf("can_set of %s = %v", n.Name, n.CanSet)
		}
	}
}

// Review TGR-I2: a member who may set targets but not read orders gets the write committed and
// answered 204, never the board the GET would refuse them.
func TestE2E_SalesTargets_ASaveByACallerWhoCannotReadIsAnswered204(t *testing.T) {
	now := time.Date(2026, 11, 15, 8, 0, 0, 0, time.UTC)
	f := newE2EFixtureAt(t, func() time.Time { return now })
	c := targetsClient{f: f, t: t}
	owner := f.registerAndLogin(t, "noread")
	p := permission.IdentityPermissions
	writer, tok := f.writerWith(t, owner, "writer", []string{}, []string{p.Orders.Orders.Read})
	rep := f.createMember(t, owner, "rep")
	f.assignRole(t, owner.AccessToken, rep.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	f.setManager(t, owner.AccessToken, rep.membershipID, writer.membershipID)

	f.want204(t, "save without orders.orders.read", f.authedJSON(t, http.MethodPut, "/api/v1/sales-targets/2026-12", tok, one(rep.membershipID, 100000, 0)))
	if _, b := c.get(owner.AccessToken, "?from=2026-12&to=2026-12"); nodesByID(b)[rep.membershipID].TargetPaise == nil {
		t.Error("the 204 save did not commit")
	}
}

// Review TGR-I7: a quarter spread over its months is one save: all of the months or none.
func TestE2E_SalesTargets_ASaveAcrossMonthsIsAllOrNone(t *testing.T) {
	now := time.Date(2026, 11, 15, 8, 0, 0, 0, time.UTC)
	f := newE2EFixtureAt(t, func() time.Time { return now })
	c := targetsClient{f: f, t: t}
	owner := f.registerAndLogin(t, "spread")
	rep := f.createMember(t, owner, "rep")
	f.assignRole(t, owner.AccessToken, rep.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	v := func(n int64) *int64 { return &n }
	plan := func(period string, value int64, version int) ordersports.SetSalesTargetMonthPlan {
		return ordersports.SetSalesTargetMonthPlan{Period: period, SetSalesTargetPlan: ordersports.SetSalesTargetPlan{MembershipID: rep.membershipID, ValuePaise: v(value), ExpectedVersion: version}}
	}
	// March is already set, so a spread that read it at version 0 is stale there
	if s, _, b := c.put(owner.AccessToken, "2027-03", one(rep.membershipID, 1, 0)); s != http.StatusOK {
		t.Fatalf("seed March: %d %s", s, b)
	}
	stale := ordersports.SetSalesTargetMonthsRequest{Plans: []ordersports.SetSalesTargetMonthPlan{plan("2027-01", 300000, 0), plan("2027-02", 300000, 0), plan("2027-03", 300001, 0)}}
	if s, _, b := c.putMonths(owner.AccessToken, stale); s != http.StatusConflict {
		t.Fatalf("a stale month: %d %s, want 409", s, b)
	}
	if _, b := c.get(owner.AccessToken, "?from=2027-01&to=2027-02"); nodesByID(b)[rep.membershipID].TargetPaise != nil {
		t.Fatalf("January and February were saved although March was refused: %+v", nodesByID(b)[rep.membershipID])
	}
	stale.Plans[2].ExpectedVersion = 1
	s, board, b := c.putMonths(owner.AccessToken, stale)
	if s != http.StatusOK || board.From != "2027-01" || board.To != "2027-03" {
		t.Fatalf("the spread: %d %s", s, b)
	}
	if n := nodesByID(board)[rep.membershipID]; n.TargetPaise == nil || *n.TargetPaise != 900001 {
		t.Errorf("the answer is the board of the months saved: %+v", n)
	}
	if s, _, b := c.putMonths(owner.AccessToken, ordersports.SetSalesTargetMonthsRequest{Plans: []ordersports.SetSalesTargetMonthPlan{
		plan("2027-01", 1, 1), plan("2027-02", 1, 1), plan("2027-03", 1, 2), plan("2027-04", 1, 0),
	}}); s != http.StatusUnprocessableEntity {
		t.Errorf("four months: %d %s, want 422 too_many_periods", s, b)
	}
}

// Review TGR-I6: an order is credited to the customer's rep, whoever keyed it. The owner keys an
// order for a customer assigned to the rep: the rep's achieved is the order, the owner's nothing.
func TestE2E_SalesTargets_AnOrderIsCreditedToTheCustomersRep(t *testing.T) {
	now := time.Now().UTC()
	f := newE2EFixtureAt(t, func() time.Time { return now })
	c := targetsClient{f: f, t: t}
	owner := f.registerAndLogin(t, "credit")
	rep := f.createMember(t, owner, "rep")
	f.assignRole(t, owner.AccessToken, rep.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	// this company measures orders booked (the billed basis would need the invoice too)
	booked := commercepolicy.Initial()
	booked.Version = 1
	booked.Policy.Targets.Basis = commercepolicy.TargetsBooked
	if _, err := ordersadapters.NewPolicyReplicaRepository(f.Pool, pg.NewTransactor(f.Pool)).StoreIfNewer(t.Context(), tenant.ID(owner.TenantID), booked); err != nil {
		t.Fatal(err)
	}
	lead := f.seedLeadAssignedTo(t, owner.TenantID, rep.membershipID)
	f.quoteAndOrder(t, owner.AccessToken, lead)

	_, board := c.get(owner.AccessToken, "")
	if board.Basis != commercepolicy.TargetsBooked {
		t.Fatalf("basis = %q", board.Basis)
	}
	byID := nodesByID(board)
	// ordersSampleItems: 10 boxes at ₹90, before tax
	if got := byID[rep.membershipID].AchievedPaise; got != 90000 {
		t.Errorf("the rep's achieved = %d, want the order's 90000 paise", got)
	}
	if got := byID[owner.MembershipID].AchievedPaise; got != 0 {
		t.Errorf("the owner who keyed it is credited %d, want 0", got)
	}
}

// Review TGR-I4: from day 25 the owner's Home counts the people a target is for who have none for
// next month: the members who sell, never the owner, never a dispatcher, never a leaver.
func TestE2E_SalesTargets_TheHomeCountsThePeopleWhoSell(t *testing.T) {
	now := time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC)
	f := newE2EFixtureAt(t, func() time.Time { return now })
	c := targetsClient{f: f, t: t}
	owner := f.registerAndLogin(t, "toset")
	roleID := func(name string) string { return f.roleIDByName(t, owner.AccessToken, name) }
	member := func(prefix, roleName string) createdMember {
		m := f.createMember(t, owner, prefix)
		f.assignRole(t, owner.AccessToken, m.membershipID, roleID(roleName))
		return m
	}
	manager := member("manager", role.SystemRoles.Tenant.SalesManager)
	rep := member("rep", role.SystemRoles.Tenant.SalesExecutive)
	member("rep2", role.SystemRoles.Tenant.SalesExecutive)
	member("dispatch", role.SystemRoles.Tenant.DispatchManager)
	member("accounts", role.SystemRoles.Tenant.AccountsManager)
	leaver := member("leaver", role.SystemRoles.Tenant.SalesExecutive)
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+leaver.membershipID+"/deactivate", owner.AccessToken, ports.DeactivateUserRequest{Reason: "left the company"}); r.status != http.StatusOK && r.status != http.StatusNoContent {
		t.Fatalf("deactivate: %d %s", r.status, r.body)
	}
	toSet := func() int64 {
		t.Helper()
		r := f.authedJSON(t, http.MethodGet, "/api/v1/home/summary?kind=owner", owner.AccessToken, nil)
		var s struct {
			Widgets struct {
				Today *struct {
					Items []struct {
						Kind    string `json:"kind"`
						Subject struct {
							Items *int64 `json:"items"`
						} `json:"subject"`
					} `json:"items"`
				} `json:"today"`
			} `json:"widgets"`
		}
		if r.status != http.StatusOK || json.Unmarshal(r.body, &s) != nil {
			t.Fatalf("home: %d %s", r.status, r.body)
		}
		if s.Widgets.Today == nil {
			return 0
		}
		for _, it := range s.Widgets.Today.Items {
			if it.Kind == "targets_to_set" && it.Subject.Items != nil {
				return *it.Subject.Items
			}
		}
		return 0
	}
	if got := toSet(); got != 3 {
		t.Errorf("targets to set = %d, want 3 (the manager and the two reps)", got)
	}
	if s, _, b := c.put(owner.AccessToken, "2026-12", one(rep.membershipID, 100000, 0)); s != http.StatusOK {
		t.Fatalf("set: %d %s", s, b)
	}
	if s, _, b := c.put(owner.AccessToken, "2026-12", one(manager.membershipID, 100000, 0)); s != http.StatusOK {
		t.Fatalf("set: %d %s", s, b)
	}
	if got := toSet(); got != 1 {
		t.Errorf("targets to set = %d, want 1 once two of the three are set", got)
	}

	// the grid of December offers exactly the same people
	_, board := c.get(owner.AccessToken, "?from=2026-12&to=2026-12")
	settable := 0
	for _, n := range board.Nodes {
		if n.CanSet && n.Active {
			settable++
		}
	}
	if settable != 3 {
		t.Errorf("the grid offers %d active members, want 3: %+v", settable, board.Nodes)
	}
}
