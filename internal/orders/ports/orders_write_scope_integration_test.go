//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// ADR 0076 W1, W2 and V2: every Orders write follows the read scope. A write on a record
// outside the caller's scope is the 404 of a record that does not exist and the command
// never runs; the dispatch and accounts functions hold the all scope on orders.

package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

func TestHTTP_OrdersWrites_OutsideTheScopeAre404AndNeverRun(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "wscope")
	p := permission.IdentityPermissions.Orders
	rep := f.CreateMember(t, owner, "rep")
	f.AssignRole(t, owner.AccessToken, rep.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	// a rep holding every write permission: only the scope can stop them
	f.GrantOverrides(t, owner.AccessToken, rep.MembershipID, []string{p.Orders.Manage, p.Invoices.Read}, nil)
	repTok := f.LoginToken(t, rep.Email, rep.Password)

	otherLead := f.SeedLeadAssignedTo(t, owner.TenantID, uuid.NewString())
	_, orderID := f.QuoteAndOrder(t, owner.AccessToken, otherLead)
	cr := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/quotations", owner.AccessToken,
		ordersports.CreateQuotationRequest{CustomerLeadID: otherLead, Items: hosttest.OrdersSampleItems(t, f, owner.AccessToken)})
	var draft ordersports.CreateQuotationResponse
	if cr.Status != http.StatusCreated || json.Unmarshal(cr.Body, &draft) != nil {
		t.Fatalf("create draft quotation: %d %s", cr.Status, cr.Body)
	}
	quoteID := draft.QuotationID

	unknownOrder, unknownQuote := uuid.NewString(), uuid.NewString()
	order := func(op string) func(string) string {
		return func(id string) string { return "/api/v1/orders/orders/" + id + "/" + op }
	}
	quote := func(op string) func(string) string {
		return func(id string) string { return "/api/v1/orders/quotations/" + id + "/" + op }
	}
	cases := []struct {
		name         string
		path         func(id string) string
		body         any
		unknown, own string
		wantCode     string
		// bodyOf, when set, is the body naming the order id (a receipt for the order)
		bodyOf func(id string) any
	}{
		{"revise", quote("revise"), ordersports.ReviseQuotationRequest{Items: hosttest.OrdersSampleItems(t, f, owner.AccessToken)}, unknownQuote, quoteID, "quotation_not_found", nil},
		{"approve", quote("approve"), nil, unknownQuote, quoteID, "quotation_not_found", nil},
		{"reject", quote("reject"), ordersports.RejectQuotationRequest{Reason: "no"}, unknownQuote, quoteID, "quotation_not_found", nil},
		// the scope probe answers before every body check, a missing reason (400 reason_required) included
		{"reject without a reason", quote("reject"), ordersports.RejectQuotationRequest{}, unknownQuote, quoteID, "quotation_not_found", nil},
		{"token receipt", func(string) string { return "/api/v1/orders/receipts" }, nil, unknownOrder, orderID, "order_not_found",
			func(id string) any {
				return ordersports.RecordReceiptRequest{CustomerLeadID: otherLead, AmountPaise: 100, Method: "upi",
					ReceivedOn: hosttest.BusinessToday(), OrderID: id}
			}},
		{"confirm", order("confirm"), nil, unknownOrder, orderID, "order_not_found", nil},
		{"pack", order("pack"), ordersports.PackOrderRequest{CarrierName: "c", BoxCount: 1, WeightGrams: 1}, unknownOrder, orderID, "order_not_found", nil},
		{"invoice", order("invoice"), nil, unknownOrder, orderID, "order_not_found", nil},
		{"cancel", order("cancel"), ordersports.CancelOrderRequest{Reason: "no"}, unknownOrder, orderID, "order_not_found", nil},
		{"cancel without a reason", order("cancel"), ordersports.CancelOrderRequest{}, unknownOrder, orderID, "order_not_found", nil},
		// the scope probe answers before a malformed refund date
		{"cancel with a malformed refund date", order("cancel"), ordersports.CancelOrderRequest{Reason: "no",
			Refund: &ordersports.RefundInstruction{Method: "upi", RefundedOn: "15-12-2026"}}, unknownOrder, orderID, "order_not_found", nil},
		{"complete", order("complete"), nil, unknownOrder, orderID, "order_not_found", nil},
		{"payments", order("payments"), ordersports.RecordPaymentRequest{Kind: "refund", Method: "upi", AmountPaise: 100}, unknownOrder, orderID, "order_not_found", nil},
		{"credit-notes", order("credit-notes"), hosttest.CreditLine("r", 1), unknownOrder, orderID, "order_not_found", nil},
	}
	for _, tc := range cases {
		// arch-test:serial — the rows share one fixture and the final no-write check reads their combined effect.
		t.Run(tc.name, func(t *testing.T) {
			body := func(id string) any {
				if tc.bodyOf != nil {
					return tc.bodyOf(id)
				}
				return tc.body
			}
			out := f.AuthedJSON(t, http.MethodPost, tc.path(tc.own), repTok, body(tc.own))
			unknown := f.AuthedJSON(t, http.MethodPost, tc.path(tc.unknown), repTok, body(tc.unknown))
			if out.Status != http.StatusNotFound || hosttest.ErrorCode(t, out.Body) != tc.wantCode {
				t.Fatalf("out of scope: %d %s, want 404 %s", out.Status, out.Body, tc.wantCode)
			}
			if out.Status != unknown.Status || string(out.Body) != string(unknown.Body) {
				t.Errorf("out of scope %d %s differs from unknown %d %s", out.Status, out.Body, unknown.Status, unknown.Body)
			}
		})
	}

	// in scope, the body checks still answer: the owner (all scope) without a reason is 400 reason_required
	for name, path := range map[string]string{"cancel": "/api/v1/orders/orders/" + orderID + "/cancel", "reject": "/api/v1/orders/quotations/" + quoteID + "/reject"} {
		if r := f.AuthedJSON(t, http.MethodPost, path, owner.AccessToken, ordersports.ReasonRequest{}); r.Status != http.StatusBadRequest ||
			hosttest.ErrorCode(t, r.Body) != "reason_required" {
			t.Errorf("%s in scope without a reason: %d %s, want 400 reason_required", name, r.Status, r.Body)
		}
	}

	// nothing ran
	if got := f.StateOf(t, owner.AccessToken, "/api/v1/orders/quotations/"+quoteID); got != "draft" {
		t.Errorf("quotation state = %q, want draft (no write ran)", got)
	}
	if got := f.StateOf(t, owner.AccessToken, "/api/v1/orders/orders/"+orderID); got != "quotation_approved" {
		t.Errorf("order state = %q, want quotation_approved (no write ran)", got)
	}
	r := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/orders/"+orderID+"/payments", owner.AccessToken, nil)
	var l ordersports.ListPaymentsResponse
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &l) != nil || len(l.Payments) != 0 {
		t.Errorf("payments after refused writes: %d %s, want 200 and none", r.Status, r.Body)
	}
}

// TestHTTP_QuotationCreate_NeedsTheLeadInScope: a quotation is created only on a lead the
// caller's quotation scope sees; an out-of-scope lead answers as an unknown one (ADR 0076 W3).
func TestHTTP_QuotationCreate_NeedsTheLeadInScope(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "qcreate")
	rep := f.CreateMember(t, owner, "rep")
	f.AssignRole(t, owner.AccessToken, rep.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	repTok := f.LoginToken(t, rep.Email, rep.Password)
	mine := f.SeedLeadAssignedTo(t, owner.TenantID, rep.MembershipID)
	other := f.SeedLeadAssignedTo(t, owner.TenantID, uuid.NewString())
	create := func(tok, lead string) hosttest.HttpResp {
		return f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/quotations", tok,
			ordersports.CreateQuotationRequest{CustomerLeadID: lead, Items: hosttest.OrdersSampleItems(t, f, owner.AccessToken)})
	}
	if r := create(repTok, mine); r.Status != http.StatusCreated {
		t.Errorf("create on my lead: %d %s, want 201", r.Status, r.Body)
	}
	out, unknown := create(repTok, other), create(repTok, uuid.NewString())
	if out.Status != http.StatusNotFound || hosttest.ErrorCode(t, out.Body) != "lead_not_found" {
		t.Errorf("create on a lead outside the scope: %d %s, want 404 lead_not_found", out.Status, out.Body)
	}
	if out.Status != unknown.Status || string(out.Body) != string(unknown.Body) {
		t.Errorf("out of scope %d %s differs from unknown lead %d %s", out.Status, out.Body, unknown.Status, unknown.Body)
	}
	if r := create(owner.AccessToken, other); r.Status != http.StatusCreated {
		t.Errorf("the owner (all scope) creates on any lead: %d %s, want 201", r.Status, r.Body)
	}
	// review G4 M-1: the whole-company scope still gets 404 lead_not_found for a lead that does not
	// exist, byte-identical to the rep's answer (W3)
	if r := create(owner.AccessToken, uuid.NewString()); r.Status != http.StatusNotFound || hosttest.ErrorCode(t, r.Body) != "lead_not_found" || string(r.Body) != string(unknown.Body) {
		t.Errorf("the owner on an unknown lead: %d %s, want 404 lead_not_found like %s", r.Status, r.Body, unknown.Body)
	}
}

// TestHTTP_FunctionalAll_DispatchAndAccountsSeeEveryOrder: the dispatch and accounts
// executives hold orders.orders.read_all and nothing in CRM or quotations (ADR 0076 V2).
func TestHTTP_FunctionalAll_DispatchAndAccountsSeeEveryOrder(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "funcall")
	leads := []string{
		f.SeedLeadAssignedTo(t, owner.TenantID, uuid.NewString()),
		f.SeedLeadAssignedTo(t, owner.TenantID, uuid.NewString()),
	}
	var orderIDs []string
	for _, l := range leads {
		_, o := f.QuoteAndOrder(t, owner.AccessToken, l)
		orderIDs = append(orderIDs, o)
	}
	for _, roleName := range []string{role.SystemRoles.Tenant.DispatchExecutive, role.SystemRoles.Tenant.AccountsExecutive} {
		m := f.CreateMember(t, owner, "fn")
		f.AssignRole(t, owner.AccessToken, m.MembershipID, f.RoleIDByName(t, owner.AccessToken, roleName))
		tok := f.LoginToken(t, m.Email, m.Password)
		_, page, body := hosttest.ListOrders(t, f, tok, "", nil)
		if len(page.Items) != len(orderIDs) {
			t.Errorf("%s: order list has %d items, want %d (%s)", roleName, len(page.Items), len(orderIDs), body)
		}
		for _, id := range orderIDs {
			if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/orders/"+id, tok, nil); r.Status != http.StatusOK {
				t.Errorf("%s: GET order: %d %s, want 200", roleName, r.Status, r.Body)
			}
		}
		// no quotation access at all
		if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/quotations", tok, nil); r.Status != http.StatusForbidden {
			t.Errorf("%s: quotation list: %d %s, want 403", roleName, r.Status, r.Body)
		}
	}
	// accounts reads payments of every order, and records money received (a receipt) from the customer of any lead
	acc := f.CreateMember(t, owner, "acc")
	f.AssignRole(t, owner.AccessToken, acc.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.AccountsExecutive))
	accTok := f.LoginToken(t, acc.Email, acc.Password)
	for _, lead := range leads {
		if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/receipts", accTok, ordersports.RecordReceiptRequest{CustomerLeadID: lead, AmountPaise: 100,
			Method: "upi", ReceivedOn: hosttest.BusinessToday()}); r.Status != http.StatusCreated {
			t.Errorf("accounts record a receipt: %d %s, want 201", r.Status, r.Body)
		}
	}
	for _, id := range orderIDs {
		if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/orders/"+id+"/payments", accTok, nil); r.Status != http.StatusOK {
			t.Errorf("accounts list payments: %d %s, want 200", r.Status, r.Body)
		}
	}
}
