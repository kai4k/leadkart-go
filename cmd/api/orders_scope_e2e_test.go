//go:build integration

// arch-test:no-timeout-needed — newE2EFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// ADR 0075: which orders and quotations a caller sees is decided by permissions
// on their roles: none = those on leads assigned to them (own); read_team = their
// own plus everyone under them in the reporting hierarchy; read_all = the whole
// company. A record outside the scope is a 404 on the detail and absent from the
// list.

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// seedLeadAssignedTo inserts a CRM lead assigned to membershipID and returns its id.
func (f e2eFixture) seedLeadAssignedTo(t *testing.T, tenantID, membershipID string) string {
	t.Helper()
	id := uuid.NewString()
	err := pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), tenantID, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, assignee_membership_id, assigned_at, created_at)
VALUES ($1, $2, 'new', 'warm', 'Scope Lead', '+919876543210', $3, now(), now())`, id, tenantID, membershipID)
		return err
	})
	if err != nil {
		t.Fatalf("seed lead: %v", err)
	}
	return id
}

// quoteAndOrder has the owner quote lead and approve it; it returns both ids.
func (f e2eFixture) quoteAndOrder(t *testing.T, ownerTok, lead string) (quotationID, orderID string) {
	t.Helper()
	r := f.authedJSON(t, http.MethodPost, "/api/v1/orders/quotations", ownerTok,
		ordersports.CreateQuotationRequest{CustomerLeadID: lead, Items: ordersSampleItems()})
	var c ordersports.CreateQuotationResponse
	if r.status != http.StatusCreated || json.Unmarshal(r.body, &c) != nil {
		t.Fatalf("create quotation: %d %s", r.status, r.body)
	}
	a := f.authedJSON(t, http.MethodPost, "/api/v1/orders/quotations/"+c.QuotationID+"/approve", ownerTok, nil)
	var ap ordersports.ApproveQuotationResponse
	if a.status != http.StatusOK || json.Unmarshal(a.body, &ap) != nil {
		t.Fatalf("approve: %d %s", a.status, a.body)
	}
	time.Sleep(5 * time.Millisecond) // arch-test:wait-justified — distinct created_at keeps list order deterministic
	return c.QuotationID, ap.OrderID
}

func idsOf[T any](items []T, id func(T) string) []string { // arch-test:bare-any-generic — projection helper
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, id(it))
	}
	slices.Sort(out)
	return out
}

func TestE2E_OrdersAndQuotations_ScopeFollowsPermissions(t *testing.T) {
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "scope")
	roleID := func(name string) string { return f.roleIDByName(t, owner.AccessToken, name) }

	team := f.createMember(t, owner, "teamlead")
	f.assignRole(t, owner.AccessToken, team.membershipID, roleID(role.SystemRoles.Tenant.TeamLead))
	report := f.createMember(t, owner, "report")
	f.assignRole(t, owner.AccessToken, report.membershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
	peer := f.createMember(t, owner, "peer")
	f.assignRole(t, owner.AccessToken, peer.membershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
	manager := f.createMember(t, owner, "manager")
	f.assignRole(t, owner.AccessToken, manager.membershipID, roleID(role.SystemRoles.Tenant.SalesManager))
	if r := f.authedJSON(t, http.MethodPut, "/api/v1/users/"+report.membershipID+"/manager", owner.AccessToken,
		ports.AssignUserManagerRequest{ManagerID: team.membershipID}); r.status != http.StatusOK {
		t.Fatalf("report -> team lead: %d %s", r.status, r.body)
	}
	teamTok := f.loginToken(t, team.email, team.password)
	reportTok := f.loginToken(t, report.email, report.password)
	peerTok := f.loginToken(t, peer.email, peer.password)
	managerTok := f.loginToken(t, manager.email, manager.password)

	teamLead := f.seedLeadAssignedTo(t, owner.TenantID, team.membershipID)
	reportLead := f.seedLeadAssignedTo(t, owner.TenantID, report.membershipID)
	peerLead := f.seedLeadAssignedTo(t, owner.TenantID, peer.membershipID)
	orders := map[string][2]string{} // lead -> {quotation, order}
	for _, lead := range []string{teamLead, reportLead, peerLead} {
		q, o := f.quoteAndOrder(t, owner.AccessToken, lead)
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
		{"all: a manager holding read_all sees the whole company", managerTok, []string{teamLead, reportLead, peerLead}, nil},
		{"all: the company owner (tenant.admin) sees the whole company", owner.AccessToken, []string{teamLead, reportLead, peerLead}, nil},
	}
	for _, tc := range cases {
		wantQ, wantO := want(tc.visible...)
		_, gotOrders, body := listOrders(t, f, tc.tok, "", nil)
		if got := idsOf(gotOrders.Items, func(o ordersports.OrderDto) string { return o.ID }); !slices.Equal(got, wantO) {
			t.Errorf("%s: order list = %v, want %v (%s)", tc.name, got, wantO, body)
		}
		_, gotQuotes, body := listQuotations(t, f, tc.tok, "", nil)
		if got := idsOf(gotQuotes.Items, func(q ordersports.QuotationDto) string { return q.ID }); !slices.Equal(got, wantQ) {
			t.Errorf("%s: quotation list = %v, want %v (%s)", tc.name, got, wantQ, body)
		}
		for _, l := range tc.visible {
			if r := f.authedJSON(t, http.MethodGet, "/api/v1/orders/orders/"+orders[l][1], tc.tok, nil); r.status != http.StatusOK {
				t.Errorf("%s: GET own-scope order: %d %s, want 200", tc.name, r.status, r.body)
			}
			if r := f.authedJSON(t, http.MethodGet, "/api/v1/orders/quotations/"+orders[l][0], tc.tok, nil); r.status != http.StatusOK {
				t.Errorf("%s: GET own-scope quotation: %d %s, want 200", tc.name, r.status, r.body)
			}
		}
		for _, l := range tc.hidden {
			if r := f.authedJSON(t, http.MethodGet, "/api/v1/orders/orders/"+orders[l][1], tc.tok, nil); r.status != http.StatusNotFound {
				t.Errorf("%s: GET out-of-scope order: %d %s, want 404", tc.name, r.status, r.body)
			}
			if r := f.authedJSON(t, http.MethodGet, "/api/v1/orders/quotations/"+orders[l][0], tc.tok, nil); r.status != http.StatusNotFound {
				t.Errorf("%s: GET out-of-scope quotation: %d %s, want 404", tc.name, r.status, r.body)
			}
			// the customer filter cannot reach past the scope either
			if _, filtered, _ := listOrders(t, f, tc.tok, "?customer_lead_id="+l, nil); len(filtered.Items) != 0 {
				t.Errorf("%s: customer_lead_id=%s leaked %d orders outside the scope", tc.name, l, len(filtered.Items))
			}
		}
	}
}

// TestE2E_OrdersScope_IsPermissionsNotRoleNames: the same caller changes tier the moment
// a permission is granted or revoked, whatever their role is called.
func TestE2E_OrdersScope_IsPermissionsNotRoleNames(t *testing.T) {
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "scopeperm")
	p := permission.IdentityPermissions.Orders
	exec := f.createMember(t, owner, "exec")
	f.assignRole(t, owner.AccessToken, exec.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	mine := f.seedLeadAssignedTo(t, owner.TenantID, exec.membershipID)
	other := f.seedLeadAssignedTo(t, owner.TenantID, uuid.NewString())
	_, mineOrder := f.quoteAndOrder(t, owner.AccessToken, mine)
	_, otherOrder := f.quoteAndOrder(t, owner.AccessToken, other)

	count := func(tok string) int {
		_, page, _ := listOrders(t, f, tok, "", nil)
		return len(page.Items)
	}
	tok := f.loginToken(t, exec.email, exec.password)
	if got := count(tok); got != 1 {
		t.Fatalf("a sales executive sees %d orders, want only their own", got)
	}
	f.grantOverrides(t, owner.AccessToken, exec.membershipID, []string{p.Orders.ReadAll}, nil)
	tok = f.loginToken(t, exec.email, exec.password)
	if got := count(tok); got != 2 {
		t.Fatalf("with orders.orders.read_all the executive sees %d orders, want both", got)
	}
	if r := f.authedJSON(t, http.MethodGet, "/api/v1/orders/orders/"+otherOrder, tok, nil); r.status != http.StatusOK {
		t.Errorf("read_all GET: %d %s, want 200", r.status, r.body)
	}
	f.grantOverrides(t, owner.AccessToken, exec.membershipID, []string{}, []string{p.Orders.ReadAll})
	tok = f.loginToken(t, exec.email, exec.password)
	if got := count(tok); got != 1 {
		t.Fatalf("after revoking read_all the executive sees %d orders, want only their own again", got)
	}
	if r := f.authedJSON(t, http.MethodGet, "/api/v1/orders/orders/"+mineOrder, tok, nil); r.status != http.StatusOK {
		t.Errorf("own order GET: %d %s, want 200", r.status, r.body)
	}
}
