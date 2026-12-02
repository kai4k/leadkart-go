//go:build integration

// arch-test:no-timeout-needed — newE2EFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// PUR-I26 end to end on the wired stack: the quotation is taxed between the company's state (its
// GSTIN) and the customer lead's (the state typed on the lead), each line carries its HSN, and the
// order copies the quotation's place of supply and figures by head.

package main

import (
	"encoding/json"
	"net/http"
	"testing"

	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

func TestE2E_SalesGST_PlaceOfSupplyAndHeads(t *testing.T) {
	f := newE2EFixture(t)
	owner := f.registerAndLogin(t, "salesgst")
	tok := owner.AccessToken
	if x := f.authedJSON(t, http.MethodPatch, "/api/v1/tenants/"+owner.TenantID+"/statutory", tok,
		map[string]any{"gst_number": "29ABCPE1234F1Z5", "pan_number": "ABCPE1234F", "drug_licence_number": "KA-W-22B-12345"}); x.status != http.StatusOK {
		t.Fatalf("company statutory: %d %s", x.status, x.body)
	}
	newLead := func(name, phone, state string) string {
		t.Helper()
		r := f.authedJSON(t, http.MethodPost, "/api/v1/crm/leads", tok, crmports.CreateLeadRequest{ContactName: name, PhoneE164: phone, Pincode: "411001", State: state})
		var c crmports.CreateLeadResponse
		if r.status != http.StatusCreated || json.Unmarshal(r.body, &c) != nil {
			t.Fatalf("create lead %q: %d %s", name, r.status, r.body)
		}
		return c.ID
	}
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

	// a Pune chemist: Maharashtra (27) from Karnataka (29) is IGST; 10 x ₹90 at 18%
	pune := quote(newLead("Pune Medicos", "+919800000021", "Maharashtra"))
	if pune.PlaceOfSupply != "27" || pune.CompanyStateCode != "29" {
		t.Fatalf("place of supply %q from %q, want 27 from 29", pune.PlaceOfSupply, pune.CompanyStateCode)
	}
	if pune.IGSTPaise != 16200 || pune.CGSTPaise != 0 || pune.SGSTPaise != 0 || pune.TaxPaise != 16200 || pune.GrandTotalPaise != 106200 {
		t.Errorf("between states: igst %d cgst %d sgst %d tax %d grand %d, want IGST 16200 only, grand 106200",
			pune.IGSTPaise, pune.CGSTPaise, pune.SGSTPaise, pune.TaxPaise, pune.GrandTotalPaise)
	}
	if len(pune.Items) != 1 || pune.Items[0].HSN != "30049099" {
		t.Errorf("line HSN %+v, want the product master's 30049099", pune.Items)
	}

	// a Bengaluru chemist typed as "KA", and one with no state: both within Karnataka
	for _, lead := range []string{newLead("Blr Pharma", "+919800000022", "KA"), newLead("No State Stores", "+919800000023", "")} {
		q := quote(lead)
		if q.PlaceOfSupply != "29" || q.CGSTPaise != 8100 || q.SGSTPaise != 8100 || q.IGSTPaise != 0 {
			t.Errorf("within the state: pos %q cgst %d sgst %d igst %d, want 29 and 8100 + 8100", q.PlaceOfSupply, q.CGSTPaise, q.SGSTPaise, q.IGSTPaise)
		}
	}

	// the order copies the quotation's basis and heads
	a := f.authedJSON(t, http.MethodPost, "/api/v1/orders/quotations/"+pune.ID+"/approve", tok, nil)
	var ap ordersports.ApproveQuotationResponse
	if a.status != http.StatusOK || json.Unmarshal(a.body, &ap) != nil {
		t.Fatalf("approve: %d %s", a.status, a.body)
	}
	var o ordersports.OrderDto
	if r := f.authedJSON(t, http.MethodGet, "/api/v1/orders/orders/"+ap.OrderID, tok, nil); r.status != http.StatusOK || json.Unmarshal(r.body, &o) != nil {
		t.Fatalf("get order: %d %s", r.status, r.body)
	}
	if o.SalesTaxDto != pune.SalesTaxDto || o.GrandTotalPaise != pune.GrandTotalPaise || o.Items[0].HSN != "30049099" {
		t.Errorf("order tax %+v grand %d, want the quotation's %+v grand %d", o.SalesTaxDto, o.GrandTotalPaise, pune.SalesTaxDto, pune.GrandTotalPaise)
	}
}
