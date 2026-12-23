//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// ADR 0075: which orders and quotations a caller sees is decided by permissions
// on their roles: none = those on leads assigned to them (own); read_team = their
// own plus everyone under them in the reporting hierarchy; read_all = the whole
// company. A record outside the scope is a 404 on the detail and absent from the
// list.

package ports_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

func TestHTTP_OrdersAndQuotations_ScopeFollowsPermissions(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "scope")
	roleID := func(name string) string { return f.RoleIDByName(t, owner.AccessToken, name) }

	team := f.CreateMember(t, owner, "teamlead")
	f.AssignRole(t, owner.AccessToken, team.MembershipID, roleID(role.SystemRoles.Tenant.TeamLead))
	report := f.CreateMember(t, owner, "report")
	f.AssignRole(t, owner.AccessToken, report.MembershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
	peer := f.CreateMember(t, owner, "peer")
	f.AssignRole(t, owner.AccessToken, peer.MembershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
	manager := f.CreateMember(t, owner, "manager")
	f.AssignRole(t, owner.AccessToken, manager.MembershipID, roleID(role.SystemRoles.Tenant.SalesManager))
	if r := f.AuthedJSON(t, http.MethodPut, "/api/v1/users/"+report.MembershipID+"/manager", owner.AccessToken,
		ports.AssignUserManagerRequest{ManagerID: team.MembershipID}); r.Status != http.StatusOK {
		t.Fatalf("report -> team lead: %d %s", r.Status, r.Body)
	}
	// ADR 0076 V4: a Sales Manager follows the reporting tree, not read_all; this one runs the team lead's team
	if r := f.AuthedJSON(t, http.MethodPut, "/api/v1/users/"+team.MembershipID+"/manager", owner.AccessToken,
		ports.AssignUserManagerRequest{ManagerID: manager.MembershipID}); r.Status != http.StatusOK {
		t.Fatalf("team lead -> manager: %d %s", r.Status, r.Body)
	}
	teamTok := f.LoginToken(t, team.Email, team.Password)
	reportTok := f.LoginToken(t, report.Email, report.Password)
	peerTok := f.LoginToken(t, peer.Email, peer.Password)
	managerTok := f.LoginToken(t, manager.Email, manager.Password)

	teamLead := f.SeedLeadAssignedTo(t, owner.TenantID, team.MembershipID)
	reportLead := f.SeedLeadAssignedTo(t, owner.TenantID, report.MembershipID)
	peerLead := f.SeedLeadAssignedTo(t, owner.TenantID, peer.MembershipID)
	orders := map[string][2]string{} // lead -> {quotation, order}
	for _, lead := range []string{teamLead, reportLead, peerLead} {
		q, o := f.QuoteAndOrder(t, owner.AccessToken, lead)
		orders[lead] = [2]string{q, o}
	}
	want := func(leads ...string) (quotes, ords []string) {
		for _, l := range leads {
			quotes, ords = append(quotes, orders[l][0]), append(ords, orders[l][1])
		}
		slices.Sort(quotes)
		slices.Sort(ords)
		return quotes, ords
	}

	cases := []struct {
		name    string
		tok     string
		visible []string // leads whose records the caller sees
		hidden  []string
	}{
		{"own: a sales executive sees only the leads assigned to them", reportTok, []string{reportLead}, []string{teamLead, peerLead}},
		{"own: a peer sees only theirs", peerTok, []string{peerLead}, []string{teamLead, reportLead}},
		{"team: a team lead sees theirs and their report's, not a peer's", teamTok, []string{teamLead, reportLead}, []string{peerLead}},
		{"team: a sales manager sees the whole subtree two levels down, not a peer outside it (ADR 0076 V3, V4)", managerTok, []string{teamLead, reportLead}, []string{peerLead}},
		{"all: the company owner (tenant.admin) sees the whole company", owner.AccessToken, []string{teamLead, reportLead, peerLead}, nil},
	}
	for _, tc := range cases {
		wantQ, wantO := want(tc.visible...)
		_, gotOrders, body := hosttest.ListOrders(t, f, tc.tok, "", nil)
		if got := hosttest.IdsOf(gotOrders.Items, func(o ordersports.OrderDto) string { return o.ID }); !slices.Equal(got, wantO) {
			t.Errorf("%s: order list = %v, want %v (%s)", tc.name, got, wantO, body)
		}
		_, gotQuotes, body := hosttest.ListQuotations(t, f, tc.tok, "", nil)
		if got := hosttest.IdsOf(gotQuotes.Items, func(q ordersports.QuotationDto) string { return q.ID }); !slices.Equal(got, wantQ) {
			t.Errorf("%s: quotation list = %v, want %v (%s)", tc.name, got, wantQ, body)
		}
		for _, l := range tc.visible {
			if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/orders/"+orders[l][1], tc.tok, nil); r.Status != http.StatusOK {
				t.Errorf("%s: GET own-scope order: %d %s, want 200", tc.name, r.Status, r.Body)
			}
			if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/quotations/"+orders[l][0], tc.tok, nil); r.Status != http.StatusOK {
				t.Errorf("%s: GET own-scope quotation: %d %s, want 200", tc.name, r.Status, r.Body)
			}
		}
		for _, l := range tc.hidden {
			if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/orders/"+orders[l][1], tc.tok, nil); r.Status != http.StatusNotFound {
				t.Errorf("%s: GET out-of-scope order: %d %s, want 404", tc.name, r.Status, r.Body)
			}
			if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/quotations/"+orders[l][0], tc.tok, nil); r.Status != http.StatusNotFound {
				t.Errorf("%s: GET out-of-scope quotation: %d %s, want 404", tc.name, r.Status, r.Body)
			}
			// the customer filter cannot reach past the scope either
			if _, filtered, _ := hosttest.ListOrders(t, f, tc.tok, "?customer_lead_id="+l, nil); len(filtered.Items) != 0 {
				t.Errorf("%s: customer_lead_id=%s leaked %d orders outside the scope", tc.name, l, len(filtered.Items))
			}
		}
	}
}

// TestHTTP_OrderSubResources_FollowTheOrderLeadScope: an order's payments and invoice read
// like the order (out of scope = 404 order_not_found, the answer of an order that does not
// exist), and a write on a sub-resource whose order the caller cannot see is the same 404
// and the command never runs (ADR 0076 W1).
func TestHTTP_OrderSubResources_FollowTheOrderLeadScope(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "scopesub")
	p := permission.IdentityPermissions.Orders
	exec := f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive)
	mine, other := f.CreateMember(t, owner, "mine"), f.CreateMember(t, owner, "other")
	for _, m := range []hosttest.CreatedMember{mine, other} {
		f.AssignRole(t, owner.AccessToken, m.MembershipID, exec)
		f.GrantOverrides(t, owner.AccessToken, m.MembershipID, []string{p.Invoices.Read, p.Payments.Record}, nil)
	}
	mineTok := f.LoginToken(t, mine.Email, mine.Password)
	mineLead := f.SeedLeadAssignedTo(t, owner.TenantID, mine.MembershipID)
	otherLead := f.SeedLeadAssignedTo(t, owner.TenantID, other.MembershipID)
	_, mineOrder := f.QuoteAndOrder(t, owner.AccessToken, mineLead)
	_, otherOrder := f.QuoteAndOrder(t, owner.AccessToken, otherLead)
	path := func(id string) string { return "/api/v1/orders/orders/" + id }
	// a refund of what was paid on the order: the payments route records refunds only (plan 2 Task 13)
	pay := ordersports.RecordPaymentRequest{Kind: "refund", Method: "upi", AmountPaise: 50}

	// each order is paid by a cleared cheque: its clearance writes one payment on it
	hosttest.ClearedChequeOn(t, f, owner.AccessToken, mineLead, mineOrder, 100)
	hosttest.ClearedChequeOn(t, f, owner.AccessToken, otherLead, otherOrder, 100)
	paymentCount := func(tok, id string) (status, n int, code string) {
		r := f.AuthedJSON(t, http.MethodGet, path(id)+"/payments", tok, nil)
		var l ordersports.ListPaymentsResponse
		if r.Status == http.StatusOK && json.Unmarshal(r.Body, &l) != nil {
			t.Fatalf("decode payments: %s", r.Body)
		}
		if r.Status == http.StatusNotFound {
			code = hosttest.ErrorCode(t, r.Body)
		}
		return r.Status, len(l.Payments), code
	}

	if s, n, _ := paymentCount(mineTok, mineOrder); s != http.StatusOK || n != 1 {
		t.Errorf("own order payments: %d, %d rows, want 200 and 1", s, n)
	}
	if s, _, code := paymentCount(mineTok, otherOrder); s != http.StatusNotFound || code != "order_not_found" {
		t.Errorf("out-of-scope payments: %d %s, want 404 order_not_found", s, code)
	}
	if s, n, _ := paymentCount(owner.AccessToken, otherOrder); s != http.StatusOK || n != 1 {
		t.Errorf("owner (all) payments: %d, %d rows, want 200 and 1", s, n)
	}
	// invoice GET: none exists yet, so the in-scope answer is invoice_not_found; out of scope
	// is order_not_found, indistinguishable from an unknown order
	for id, want := range map[string]string{mineOrder: "invoice_not_found", otherOrder: "order_not_found", uuid.NewString(): "order_not_found"} {
		r := f.AuthedJSON(t, http.MethodGet, path(id)+"/invoice", mineTok, nil)
		if r.Status != http.StatusNotFound || hosttest.ErrorCode(t, r.Body) != want {
			t.Errorf("GET invoice %s: %d %s, want 404 %s", id, r.Status, r.Body, want)
		}
	}
	// writes (ADR 0076 W1): in scope answers the envelope; out of scope is 404 order_not_found
	// and the command never runs
	if r := f.AuthedJSON(t, http.MethodPost, path(mineOrder)+"/payments", mineTok, pay); r.Status != http.StatusCreated {
		t.Errorf("in-scope payment write: %d %s, want 201", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPost, path(otherOrder)+"/payments", mineTok, pay); r.Status != http.StatusNotFound || hosttest.ErrorCode(t, r.Body) != "order_not_found" {
		t.Errorf("out-of-scope payment write: %d %s, want 404 order_not_found", r.Status, r.Body)
	}
	if _, n, _ := paymentCount(owner.AccessToken, otherOrder); n != 1 {
		t.Errorf("the out-of-scope write must not run: %d payments, want 1", n)
	}
}

// TestHTTP_OrdersScope_IsPermissionsNotRoleNames: the same caller changes tier the moment
// a permission is granted or revoked, whatever their role is called.
func TestHTTP_OrdersScope_IsPermissionsNotRoleNames(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "scopeperm")
	p := permission.IdentityPermissions.Orders
	exec := f.CreateMember(t, owner, "exec")
	f.AssignRole(t, owner.AccessToken, exec.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	mine := f.SeedLeadAssignedTo(t, owner.TenantID, exec.MembershipID)
	other := f.SeedLeadAssignedTo(t, owner.TenantID, uuid.NewString())
	_, mineOrder := f.QuoteAndOrder(t, owner.AccessToken, mine)
	_, otherOrder := f.QuoteAndOrder(t, owner.AccessToken, other)

	count := func(tok string) int {
		_, page, _ := hosttest.ListOrders(t, f, tok, "", nil)
		return len(page.Items)
	}
	tok := f.LoginToken(t, exec.Email, exec.Password)
	if got := count(tok); got != 1 {
		t.Fatalf("a sales executive sees %d orders, want only their own", got)
	}
	f.GrantOverrides(t, owner.AccessToken, exec.MembershipID, []string{p.Orders.ReadAll}, nil)
	tok = f.LoginToken(t, exec.Email, exec.Password)
	if got := count(tok); got != 2 {
		t.Fatalf("with orders.orders.read_all the executive sees %d orders, want both", got)
	}
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/orders/"+otherOrder, tok, nil); r.Status != http.StatusOK {
		t.Errorf("read_all GET: %d %s, want 200", r.Status, r.Body)
	}
	f.GrantOverrides(t, owner.AccessToken, exec.MembershipID, []string{}, []string{p.Orders.ReadAll})
	tok = f.LoginToken(t, exec.Email, exec.Password)
	if got := count(tok); got != 1 {
		t.Fatalf("after revoking read_all the executive sees %d orders, want only their own again", got)
	}
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/orders/"+mineOrder, tok, nil); r.Status != http.StatusOK {
		t.Errorf("own order GET: %d %s, want 200", r.Status, r.Body)
	}
}
