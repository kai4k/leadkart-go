//go:build integration

// arch-test:raw-sql-reason — // plants leads assigned up and down the reporting tree — the assignment route
// cannot place a lead under another member.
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
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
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

// seedLeadAssignedTo inserts a CRM lead assigned to membershipID and returns its id. It is a customer
// the company can quote: the lead's state is recorded (Karnataka, 29) and the company has a GSTIN
// ([e2eFixture.gstRegister]), the two facts a sale's GST needs (GOR-I1, GOR-I2); the lead's address
// and pincode let its goods be dispatched (workbook importer Task 4).
func (f e2eFixture) seedLeadAssignedTo(t *testing.T, tenantID, membershipID string) string {
	t.Helper()
	f.gstRegister(t, tenantID)
	id := uuid.NewString()
	err := pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), tenantID, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, assignee_membership_id, assigned_at, created_at, state_code,
                           address_line1, pincode)
VALUES ($1, $2, 'new', 'warm', 'Scope Lead', $4, $3, now(), now(), '29', '12 MG Road', '560001')`, id, tenantID, membershipID, uniquePhone())
		return err
	})
	if err != nil {
		t.Fatalf("seed lead: %v", err)
	}
	return id
}

// e2eGSTIN is the GSTIN the fixtures give a company that sells: registered in Karnataka (29).
const e2eGSTIN = "29ABCPE1234F1Z5"

// gstRegister records [e2eGSTIN] on the company when it has no GSTIN: a company charges GST, and so
// quotes, only with one (GOR-I2). It also records the company's address in Karnataka when it has none:
// an invoice needs the company's state (workbook importer Task 4). A fixture shortcut on the company row;
// the statutory and profile routes have their own tests. A company that already has a GSTIN or an
// address keeps it.
func (f e2eFixture) gstRegister(t *testing.T, tenantID string) {
	t.Helper()
	err := pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), tenantID, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE identity.tenants SET gst_number = $2 WHERE id = $1 AND gst_number = ''`, tenantID, e2eGSTIN)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
UPDATE identity.tenants
SET    admin_address_street = '12 MG Road', admin_address_city = 'Bengaluru', admin_address_district = 'Bengaluru Urban',
       admin_address_state = 'Karnataka', admin_address_state_code = 'KA', admin_address_pincode = '560001'
WHERE  id = $1 AND admin_address_street = '' AND admin_address_city = '' AND admin_address_pincode = ''`, tenantID)
		return err
	})
	if err != nil {
		t.Fatalf("register the company for GST: %v", err)
	}
}

// leadFor seeds a lead in the company the token belongs to (read from the token's own tenant claim)
// and returns its id: quotation create answers 404 lead_not_found for a lead that does not exist,
// whatever the caller's scope (review G4 M-1), so a flow that quotes needs a real customer.
func (f e2eFixture) leadFor(t *testing.T, tok string) string {
	t.Helper()
	return f.seedLeadAssignedTo(t, tenantOfToken(t, tok), uuid.NewString())
}

// tenantOfToken is the company a token belongs to (its own tenant claim).
func tenantOfToken(t *testing.T, tok string) string {
	t.Helper()
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		t.Fatalf("not a JWT: %q", tok)
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("token payload: %v", err)
	}
	var claims struct {
		TenantID string `json:"tenant_id"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil || claims.TenantID == "" {
		t.Fatalf("token tenant claim: %v (%s)", err, payload)
	}
	return claims.TenantID
}

// quoteAndOrder has the owner quote lead and approve it; it returns both ids.
func (f e2eFixture) quoteAndOrder(t *testing.T, ownerTok, lead string) (quotationID, orderID string) {
	t.Helper()
	r := f.authedJSON(t, http.MethodPost, "/api/v1/orders/quotations", ownerTok,
		ordersports.CreateQuotationRequest{CustomerLeadID: lead, Items: ordersSampleItems(t, f, ownerTok)})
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
	// ADR 0076 V4: a Sales Manager follows the reporting tree, not read_all; this one runs the team lead's team
	if r := f.authedJSON(t, http.MethodPut, "/api/v1/users/"+team.membershipID+"/manager", owner.AccessToken,
		ports.AssignUserManagerRequest{ManagerID: manager.membershipID}); r.status != http.StatusOK {
		t.Fatalf("team lead -> manager: %d %s", r.status, r.body)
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
		{"team: a sales manager sees the whole subtree two levels down, not a peer outside it (ADR 0076 V3, V4)", managerTok, []string{teamLead, reportLead}, []string{peerLead}},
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

// TestE2E_OrderSubResources_FollowTheOrderLeadScope: an order's payments and invoice read
// like the order (out of scope = 404 order_not_found, the answer of an order that does not
// exist), and a write on a sub-resource whose order the caller cannot see is the same 404
// and the command never runs (ADR 0076 W1).
func TestE2E_OrderSubResources_FollowTheOrderLeadScope(t *testing.T) {
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "scopesub")
	p := permission.IdentityPermissions.Orders
	exec := f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive)
	mine, other := f.createMember(t, owner, "mine"), f.createMember(t, owner, "other")
	for _, m := range []createdMember{mine, other} {
		f.assignRole(t, owner.AccessToken, m.membershipID, exec)
		f.grantOverrides(t, owner.AccessToken, m.membershipID, []string{p.Invoices.Read, p.Payments.Record}, nil)
	}
	mineTok := f.loginToken(t, mine.email, mine.password)
	mineLead := f.seedLeadAssignedTo(t, owner.TenantID, mine.membershipID)
	otherLead := f.seedLeadAssignedTo(t, owner.TenantID, other.membershipID)
	_, mineOrder := f.quoteAndOrder(t, owner.AccessToken, mineLead)
	_, otherOrder := f.quoteAndOrder(t, owner.AccessToken, otherLead)
	path := func(id string) string { return "/api/v1/orders/orders/" + id }
	// a refund of what was paid on the order: the payments route records refunds only (plan 2 Task 13)
	pay := ordersports.RecordPaymentRequest{Kind: "refund", Method: "upi", AmountPaise: 50}

	// each order is paid by a cleared cheque: its clearance writes one payment on it
	clearedChequeOn(t, f, owner.AccessToken, mineLead, mineOrder, 100)
	clearedChequeOn(t, f, owner.AccessToken, otherLead, otherOrder, 100)
	paymentCount := func(tok, id string) (status, n int, code string) {
		r := f.authedJSON(t, http.MethodGet, path(id)+"/payments", tok, nil)
		var l ordersports.ListPaymentsResponse
		if r.status == http.StatusOK && json.Unmarshal(r.body, &l) != nil {
			t.Fatalf("decode payments: %s", r.body)
		}
		if r.status == http.StatusNotFound {
			code = errorCode(t, r.body)
		}
		return r.status, len(l.Payments), code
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
		r := f.authedJSON(t, http.MethodGet, path(id)+"/invoice", mineTok, nil)
		if r.status != http.StatusNotFound || errorCode(t, r.body) != want {
			t.Errorf("GET invoice %s: %d %s, want 404 %s", id, r.status, r.body, want)
		}
	}
	// writes (ADR 0076 W1): in scope answers the envelope; out of scope is 404 order_not_found
	// and the command never runs
	if r := f.authedJSON(t, http.MethodPost, path(mineOrder)+"/payments", mineTok, pay); r.status != http.StatusCreated {
		t.Errorf("in-scope payment write: %d %s, want 201", r.status, r.body)
	}
	if r := f.authedJSON(t, http.MethodPost, path(otherOrder)+"/payments", mineTok, pay); r.status != http.StatusNotFound || errorCode(t, r.body) != "order_not_found" {
		t.Errorf("out-of-scope payment write: %d %s, want 404 order_not_found", r.status, r.body)
	}
	if _, n, _ := paymentCount(owner.AccessToken, otherOrder); n != 1 {
		t.Errorf("the out-of-scope write must not run: %d payments, want 1", n)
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
