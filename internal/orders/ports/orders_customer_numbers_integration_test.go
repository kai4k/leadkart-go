//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// LB-7, LB-8, LB-9 and LB-10 end to end on the wired stack: the customer's name on orders and
// quotations, their human numbers, the credit notes of an order, and the customer-name search.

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
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

func TestHTTP_OrdersCustomerNamesNumbersAndSearch(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "ordernames")
	tok := owner.AccessToken
	f.GstRegister(t, owner.TenantID)

	newLead := func(name, phone string) string {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodPost, "/api/v1/crm/leads", tok, crmports.CreateLeadRequest{ContactName: name, PhoneE164: phone, Pincode: "452001", StateCode: "23"})
		var c crmports.CreateLeadResponse
		if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &c) != nil {
			t.Fatalf("create lead %q: %d %s", name, r.Status, r.Body)
		}
		return c.ID
	}
	gupta := newLead("Gupta Medical Store", "+919800000011")
	sai := newLead("Sai Chemist", "+919800000012")

	quote := func(lead string) ordersports.QuotationDto {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/quotations", tok, ordersports.CreateQuotationRequest{CustomerLeadID: lead, Items: hosttest.OrdersSampleItems(t, f, tok)})
		var c ordersports.CreateQuotationResponse
		if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &c) != nil {
			t.Fatalf("create quotation: %d %s", r.Status, r.Body)
		}
		g := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/quotations/"+c.QuotationID, tok, nil)
		var q ordersports.QuotationDto
		if g.Status != http.StatusOK || json.Unmarshal(g.Body, &q) != nil {
			t.Fatalf("get quotation: %d %s", g.Status, g.Body)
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
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/quotations", tok, nil); r.Status != http.StatusOK || json.Unmarshal(r.Body, &list) != nil || len(list.Items) != 2 {
		t.Fatalf("list quotations: %d %s", r.Status, r.Body)
	}
	if list.Items[0].CustomerName != "Sai Chemist" || list.Items[1].CustomerName != "Gupta Medical Store" {
		t.Errorf("list rows name %q, %q, want newest first with their customers", list.Items[0].CustomerName, list.Items[1].CustomerName)
	}

	// LB-10
	var found ordersports.ListQuotationsResponse
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/quotations?customer=GUP", tok, nil); r.Status != http.StatusOK || json.Unmarshal(r.Body, &found) != nil || len(found.Items) != 1 || found.Items[0].ID != q1.ID {
		t.Errorf("customer=GUP: %d %s, want exactly the Gupta quotation", r.Status, r.Body)
	}
	var none ordersports.ListQuotationsResponse
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/quotations?customer=zzz", tok, nil); r.Status != http.StatusOK || json.Unmarshal(r.Body, &none) != nil || none.Items == nil || len(none.Items) != 0 {
		t.Errorf("customer=zzz: %d %s, want {\"items\":[]} (RG2-M10: a non-empty body is not an empty page)", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/quotations?customer=gu", tok, nil); r.Status != http.StatusBadRequest {
		t.Errorf("customer=gu: %d %s, want 400 customer_query_too_short", r.Status, r.Body)
	}

	// LB-8 and LB-7 on the order the second quotation seeds
	a := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/quotations/"+q2.ID+"/approve", tok, nil)
	var ap ordersports.ApproveQuotationResponse
	if a.Status != http.StatusOK || json.Unmarshal(a.Body, &ap) != nil {
		t.Fatalf("approve: %d %s", a.Status, a.Body)
	}
	var o ordersports.OrderDto
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/orders/"+ap.OrderID, tok, nil); r.Status != http.StatusOK || json.Unmarshal(r.Body, &o) != nil {
		t.Fatalf("get order: %d %s", r.Status, r.Body)
	}
	if o.NumberDisplay != "SO-0001" || o.CustomerName != "Sai Chemist" {
		t.Errorf("order %q for %q, want SO-0001 for Sai Chemist (its own sequence, not the quotation's)", o.NumberDisplay, o.CustomerName)
	}
	if o.GrandTotalPaise != q2.GrandTotalPaise || o.TaxPaise != q2.TaxPaise {
		t.Errorf("order totals %d/%d, want the quotation's %d/%d (one money rule, RW2-1)", o.GrandTotalPaise, o.TaxPaise, q2.GrandTotalPaise, q2.TaxPaise)
	}
	var olist ordersports.ListOrdersResponse
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/orders?customer=sai", tok, nil); r.Status != http.StatusOK || json.Unmarshal(r.Body, &olist) != nil || len(olist.Items) != 1 || olist.Items[0].ID != ap.OrderID {
		t.Errorf("orders?customer=sai: %d %s, want the one order", r.Status, r.Body)
	}

	// LB-9: no invoice yet, so no credit notes: an empty list, not an error
	var notes ordersports.ListCreditNotesResponse
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/orders/"+ap.OrderID+"/credit-notes", tok, nil); r.Status != http.StatusOK || json.Unmarshal(r.Body, &notes) != nil || notes.CreditNotes == nil || len(notes.CreditNotes) != 0 {
		t.Errorf("credit notes of an order with no invoice: %d %s, want 200 {\"credit_notes\":[]}", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/orders/00000000-0000-7000-8000-000000000001/credit-notes", tok, nil); r.Status != http.StatusNotFound {
		t.Errorf("credit notes of an unknown order: %d %s, want 404", r.Status, r.Body)
	}
}

// RG2-M10 / RG2-I1: a restricted caller's customer search stays inside their scope on the wired stack.
// Two "Sharma" customers: one is the Sales Executive's, one a colleague's. The executive searching
// "sharma" finds their own customer's quotation only; the owner (whole company) finds both.
func TestHTTP_CustomerSearch_StaysInsideTheCallersScope(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "searchscope")
	exec := f.CreateMember(t, owner, "exec")
	f.AssignRole(t, owner.AccessToken, exec.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	colleague := f.CreateMember(t, owner, "colleague")
	// a company quotes only with a GSTIN (GOR-I2)
	f.GstRegister(t, owner.TenantID)
	lead := func(name, assignee string) string { // the owner hands each new lead to its member (needs assign)
		t.Helper()
		r := f.AuthedJSON(t, http.MethodPost, "/api/v1/crm/leads", owner.AccessToken, crmports.CreateLeadRequest{
			ContactName: name, PhoneE164: hosttest.UniquePhone(), Pincode: "452001", StateCode: "23", AssigneeMembershipID: assignee,
		})
		var c crmports.CreateLeadResponse
		if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &c) != nil {
			t.Fatalf("create lead %q: %d %s", name, r.Status, r.Body)
		}
		return c.ID
	}
	mine, theirs := lead("Sharma Medical", exec.MembershipID), lead("Sharma Pharma", colleague.MembershipID)
	myQuote, _ := f.QuoteAndOrder(t, owner.AccessToken, mine)
	theirQuote, _ := f.QuoteAndOrder(t, owner.AccessToken, theirs)

	search := func(tok string) []string {
		t.Helper()
		var page ordersports.ListQuotationsResponse
		r := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/quotations?customer=sharma", tok, nil)
		if r.Status != http.StatusOK || json.Unmarshal(r.Body, &page) != nil {
			t.Fatalf("customer=sharma: %d %s", r.Status, r.Body)
		}
		return hosttest.IdsOf(page.Items, func(q ordersports.QuotationDto) string { return q.ID })
	}
	execTok := f.LoginToken(t, exec.Email, exec.Password)
	if got := search(execTok); !slices.Equal(got, []string{myQuote}) {
		t.Errorf("the executive's search = %v, want only their own customer's quotation %s", got, myQuote)
	}
	want := []string{myQuote, theirQuote}
	slices.Sort(want)
	if got := search(owner.AccessToken); !slices.Equal(got, want) {
		t.Errorf("the owner's search = %v, want both %v", got, want)
	}
}
