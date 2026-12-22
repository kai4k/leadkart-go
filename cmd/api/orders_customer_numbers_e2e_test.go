//go:build integration

// arch-test:no-timeout-needed — newE2EFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// LB-7, LB-8, LB-9 and LB-10 end to end on the wired stack: the customer's name on orders and
// quotations, their human numbers, the credit notes of an order, and the customer-name search.

package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

func TestE2E_OrdersCustomerNamesNumbersAndSearch(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "ordernames")
	tok := owner.AccessToken
	f.gstRegister(t, owner.TenantID)

	newLead := func(name, phone string) string {
		t.Helper()
		r := f.authedJSON(t, http.MethodPost, "/api/v1/crm/leads", tok, crmports.CreateLeadRequest{ContactName: name, PhoneE164: phone, Pincode: "452001", StateCode: "23"})
		var c crmports.CreateLeadResponse
		if r.status != http.StatusCreated || json.Unmarshal(r.body, &c) != nil {
			t.Fatalf("create lead %q: %d %s", name, r.status, r.body)
		}
		return c.ID
	}
	gupta := newLead("Gupta Medical Store", "+919800000011")
	sai := newLead("Sai Chemist", "+919800000012")

	quote := func(lead string) ordersports.QuotationDto {
		t.Helper()
		r := f.authedJSON(t, http.MethodPost, "/api/v1/orders/quotations", tok, ordersports.CreateQuotationRequest{CustomerLeadID: lead, Items: ordersSampleItems(t, f, tok)})
		var c ordersports.CreateQuotationResponse
		if r.status != http.StatusCreated || json.Unmarshal(r.body, &c) != nil {
			t.Fatalf("create quotation: %d %s", r.status, r.body)
		}
		g := f.authedJSON(t, http.MethodGet, "/api/v1/orders/quotations/"+c.QuotationID, tok, nil)
		var q ordersports.QuotationDto
		if g.status != http.StatusOK || json.Unmarshal(g.body, &q) != nil {
			t.Fatalf("get quotation: %d %s", g.status, g.body)
		}
		return q
	}
	q1, q2 := quote(gupta), quote(sai)
	if q1.NumberDisplay != "QT-0001" || q2.NumberDisplay != "QT-0002" {
		t.Errorf("quotation numbers %q, %q, want QT-0001, QT-0002", q1.NumberDisplay, q2.NumberDisplay)
	}
	if q1.CustomerName != "Gupta Medical Store" || q1.CustomerPhoneE164 != "+919800000011" {
		t.Errorf("quotation customer %q %q, want Gupta Medical Store and her phone", q1.CustomerName, q1.CustomerPhoneE164)
	}
	// RW2-1: the quotation carries the totals the order will (GST per line, floored)
	if q1.GrandTotalPaise == 0 || q1.GrandTotalPaise != q1.SubtotalPaise+q1.TaxPaise {
		t.Errorf("quotation totals %d + %d = %d, want a grand total that is subtotal + tax", q1.SubtotalPaise, q1.TaxPaise, q1.GrandTotalPaise)
	}

	var list ordersports.ListQuotationsResponse
	if r := f.authedJSON(t, http.MethodGet, "/api/v1/orders/quotations", tok, nil); r.status != http.StatusOK || json.Unmarshal(r.body, &list) != nil || len(list.Items) != 2 {
		t.Fatalf("list quotations: %d %s", r.status, r.body)
	}
	if list.Items[0].CustomerName != "Sai Chemist" || list.Items[1].CustomerName != "Gupta Medical Store" {
		t.Errorf("list rows name %q, %q, want newest first with their customers", list.Items[0].CustomerName, list.Items[1].CustomerName)
	}

	// LB-10
	var found ordersports.ListQuotationsResponse
	if r := f.authedJSON(t, http.MethodGet, "/api/v1/orders/quotations?customer=GUP", tok, nil); r.status != http.StatusOK || json.Unmarshal(r.body, &found) != nil || len(found.Items) != 1 || found.Items[0].ID != q1.ID {
		t.Errorf("customer=GUP: %d %s, want exactly the Gupta quotation", r.status, r.body)
	}
	var none ordersports.ListQuotationsResponse
	if r := f.authedJSON(t, http.MethodGet, "/api/v1/orders/quotations?customer=zzz", tok, nil); r.status != http.StatusOK || json.Unmarshal(r.body, &none) != nil || none.Items == nil || len(none.Items) != 0 {
		t.Errorf("customer=zzz: %d %s, want {\"items\":[]} (RG2-M10: a non-empty body is not an empty page)", r.status, r.body)
	}
	if r := f.authedJSON(t, http.MethodGet, "/api/v1/orders/quotations?customer=gu", tok, nil); r.status != http.StatusBadRequest {
		t.Errorf("customer=gu: %d %s, want 400 customer_query_too_short", r.status, r.body)
	}

	// LB-8 and LB-7 on the order the second quotation seeds
	a := f.authedJSON(t, http.MethodPost, "/api/v1/orders/quotations/"+q2.ID+"/approve", tok, nil)
	var ap ordersports.ApproveQuotationResponse
	if a.status != http.StatusOK || json.Unmarshal(a.body, &ap) != nil {
		t.Fatalf("approve: %d %s", a.status, a.body)
	}
	var o ordersports.OrderDto
	if r := f.authedJSON(t, http.MethodGet, "/api/v1/orders/orders/"+ap.OrderID, tok, nil); r.status != http.StatusOK || json.Unmarshal(r.body, &o) != nil {
		t.Fatalf("get order: %d %s", r.status, r.body)
	}
	if o.NumberDisplay != "SO-0001" || o.CustomerName != "Sai Chemist" {
		t.Errorf("order %q for %q, want SO-0001 for Sai Chemist (its own sequence, not the quotation's)", o.NumberDisplay, o.CustomerName)
	}
	if o.GrandTotalPaise != q2.GrandTotalPaise || o.TaxPaise != q2.TaxPaise {
		t.Errorf("order totals %d/%d, want the quotation's %d/%d (one money rule, RW2-1)", o.GrandTotalPaise, o.TaxPaise, q2.GrandTotalPaise, q2.TaxPaise)
	}
	var olist ordersports.ListOrdersResponse
	if r := f.authedJSON(t, http.MethodGet, "/api/v1/orders/orders?customer=sai", tok, nil); r.status != http.StatusOK || json.Unmarshal(r.body, &olist) != nil || len(olist.Items) != 1 || olist.Items[0].ID != ap.OrderID {
		t.Errorf("orders?customer=sai: %d %s, want the one order", r.status, r.body)
	}

	// LB-9: no invoice yet, so no credit notes: an empty list, not an error
	var notes ordersports.ListCreditNotesResponse
	if r := f.authedJSON(t, http.MethodGet, "/api/v1/orders/orders/"+ap.OrderID+"/credit-notes", tok, nil); r.status != http.StatusOK || json.Unmarshal(r.body, &notes) != nil || notes.CreditNotes == nil || len(notes.CreditNotes) != 0 {
		t.Errorf("credit notes of an order with no invoice: %d %s, want 200 {\"credit_notes\":[]}", r.status, r.body)
	}
	if r := f.authedJSON(t, http.MethodGet, "/api/v1/orders/orders/00000000-0000-7000-8000-000000000001/credit-notes", tok, nil); r.status != http.StatusNotFound {
		t.Errorf("credit notes of an unknown order: %d %s, want 404", r.status, r.body)
	}
}

// RG2-M10 / RG2-I1: a restricted caller's customer search stays inside their scope on the wired stack.
// Two "Sharma" customers: one is the Sales Executive's, one a colleague's. The executive searching
// "sharma" finds their own customer's quotation only; the owner (whole company) finds both.
func TestE2E_CustomerSearch_StaysInsideTheCallersScope(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "searchscope")
	exec := f.createMember(t, owner, "exec")
	f.assignRole(t, owner.AccessToken, exec.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	colleague := f.createMember(t, owner, "colleague")
	// a company quotes only with a GSTIN (GOR-I2)
	f.gstRegister(t, owner.TenantID)
	lead := func(name, assignee string) string { // the owner hands each new lead to its member (needs assign)
		t.Helper()
		r := f.authedJSON(t, http.MethodPost, "/api/v1/crm/leads", owner.AccessToken, crmports.CreateLeadRequest{
			ContactName: name, PhoneE164: uniquePhone(), Pincode: "452001", StateCode: "23", AssigneeMembershipID: assignee,
		})
		var c crmports.CreateLeadResponse
		if r.status != http.StatusCreated || json.Unmarshal(r.body, &c) != nil {
			t.Fatalf("create lead %q: %d %s", name, r.status, r.body)
		}
		return c.ID
	}
	mine, theirs := lead("Sharma Medical", exec.membershipID), lead("Sharma Pharma", colleague.membershipID)
	myQuote, _ := f.quoteAndOrder(t, owner.AccessToken, mine)
	theirQuote, _ := f.quoteAndOrder(t, owner.AccessToken, theirs)

	search := func(tok string) []string {
		t.Helper()
		var page ordersports.ListQuotationsResponse
		r := f.authedJSON(t, http.MethodGet, "/api/v1/orders/quotations?customer=sharma", tok, nil)
		if r.status != http.StatusOK || json.Unmarshal(r.body, &page) != nil {
			t.Fatalf("customer=sharma: %d %s", r.status, r.body)
		}
		return idsOf(page.Items, func(q ordersports.QuotationDto) string { return q.ID })
	}
	execTok := f.loginToken(t, exec.email, exec.password)
	if got := search(execTok); !slices.Equal(got, []string{myQuote}) {
		t.Errorf("the executive's search = %v, want only their own customer's quotation %s", got, myQuote)
	}
	want := []string{myQuote, theirQuote}
	slices.Sort(want)
	if got := search(owner.AccessToken); !slices.Equal(got, want) {
		t.Errorf("the owner's search = %v, want both %v", got, want)
	}
}
