//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// PUR-I26, GOR-I1, GOR-I2 end to end on the wired stack: the quotation is taxed between the company's
// state (its GSTIN) and the customer lead's (the GST state code picked on the lead), each line carries
// its HSN, and the order copies the quotation's place of supply and figures by head. A lead whose state
// is not recorded, or a misspelt state, is never taxed as a supply within the state; a company without
// a GSTIN charges no GST.

package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"

	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

func TestHTTP_SalesGST_PlaceOfSupplyAndHeads(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "salesgst")
	tok := owner.AccessToken
	newLead := func(name, phone, stateCode string) string {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodPost, "/api/v1/crm/leads", tok, crmports.CreateLeadRequest{ContactName: name, PhoneE164: phone, Pincode: "411001", StateCode: stateCode})
		var c crmports.CreateLeadResponse
		if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &c) != nil {
			t.Fatalf("create lead %q: %d %s", name, r.Status, r.Body)
		}
		return c.ID
	}
	post := func(lead string) hosttest.HttpResp {
		t.Helper()
		return f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/quotations", tok, ordersports.CreateQuotationRequest{CustomerLeadID: lead, Items: hosttest.OrdersSampleItems(t, f, tok)})
	}
	// refused asserts the 422 missing_field problem: the kind of record and the field it misses, quoting,
	// and (path != "") the request member it concerns.
	refused := func(r hosttest.HttpResp, kind, field, path string) {
		t.Helper()
		var er struct {
			Error   string              `json:"error"`
			Errors  map[string][]string `json:"errors"`
			Missing struct {
				Kind, Field, Action string
			} `json:"missing"`
		}
		if r.Status != http.StatusUnprocessableEntity || json.Unmarshal(r.Body, &er) != nil || er.Error != "missing_field" {
			t.Fatalf("quote: %d %s, want 422 missing_field", r.Status, r.Body)
		}
		if er.Missing.Kind != kind || er.Missing.Field != field || er.Missing.Action != "quoting" {
			t.Fatalf("quote: missing %+v, want %s %s quoting", er.Missing, kind, field)
		}
		if path != "" && (len(er.Errors[path]) != 1 || er.Errors[path][0] != "missing_field") {
			t.Fatalf("quote: errors %v, want %s: [missing_field]", er.Errors, path)
		}
	}
	quote := func(lead string) ordersports.QuotationDto {
		t.Helper()
		r := post(lead)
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

	// GOR-I2: before the company records its GSTIN, nothing is quoted with GST
	pune := newLead("Pune Medicos", "+919800000021", "27")
	refused(post(pune), "company", "gstin", "")
	if x := f.AuthedJSON(t, http.MethodPatch, "/api/v1/tenants/"+owner.TenantID+"/statutory", tok,
		map[string]any{"gst_number": "29ABCPE1234F1Z5", "pan_number": "ABCPE1234F"}); x.Status != http.StatusOK {
		t.Fatalf("company statutory: %d %s", x.Status, x.Body)
	}

	// a Pune chemist: Maharashtra (27) from Karnataka (29) is IGST; 10 x ₹90 at 18%
	q := quote(pune)
	if q.PlaceOfSupply != "27" || q.CompanyStateCode != "29" {
		t.Fatalf("place of supply %q from %q, want 27 from 29", q.PlaceOfSupply, q.CompanyStateCode)
	}
	if q.IGSTPaise != 16200 || q.CGSTPaise != 0 || q.SGSTPaise != 0 || q.TaxPaise != 16200 || q.GrandTotalPaise != 106200 {
		t.Errorf("between states: igst %d cgst %d sgst %d tax %d grand %d, want IGST 16200 only, grand 106200",
			q.IGSTPaise, q.CGSTPaise, q.SGSTPaise, q.TaxPaise, q.GrandTotalPaise)
	}
	if len(q.Items) != 1 || q.Items[0].HSN != "30049099" {
		t.Errorf("line HSN %+v, want the product master's 30049099", q.Items)
	}

	// a Bengaluru chemist (29): within Karnataka
	if w := quote(newLead("Blr Pharma", "+919800000022", "29")); w.PlaceOfSupply != "29" || w.CGSTPaise != 8100 || w.SGSTPaise != 8100 || w.IGSTPaise != 0 {
		t.Errorf("within the state: pos %q cgst %d sgst %d igst %d, want 29 and 8100 + 8100", w.PlaceOfSupply, w.CGSTPaise, w.SGSTPaise, w.IGSTPaise)
	}

	// GOR-I1: a lead with no state is refused on customer_lead_id, never taxed where the company is
	noState := newLead("No State Stores", "+919800000023", "")
	refused(post(noState), "customer", "state_code", "customer_lead_id")
	// a misspelt state is no state: the lead refuses it on its field and nothing is guessed
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/crm/leads", tok, map[string]any{
		"contact_name": "Typo Traders", "phone_e164": "+919800000024", "pincode": "411001", "state_code": "Maharastra",
	}); r.Status != http.StatusUnprocessableEntity || hosttest.DecodeErrorCode(t, r.Body) != "state_code_invalid" {
		t.Fatalf("misspelt state: %d %s, want 422 state_code_invalid", r.Status, r.Body)
	}
	// once the state is picked, the same lead quotes
	if r := f.AuthedJSON(t, http.MethodPatch, "/api/v1/crm/leads/"+noState, tok, map[string]any{"state_code": "27"}); r.Status != http.StatusOK {
		t.Fatalf("pick the state: %d %s", r.Status, r.Body)
	}
	if got := quote(noState); got.PlaceOfSupply != "27" || got.IGSTPaise != 16200 {
		t.Errorf("after the state is picked: pos %q igst %d, want 27 and IGST 16200", got.PlaceOfSupply, got.IGSTPaise)
	}

	// the order copies the quotation's basis and heads
	a := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/quotations/"+q.ID+"/approve", tok, nil)
	var ap ordersports.ApproveQuotationResponse
	if a.Status != http.StatusOK || json.Unmarshal(a.Body, &ap) != nil {
		t.Fatalf("approve: %d %s", a.Status, a.Body)
	}
	var o ordersports.OrderDto
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/orders/"+ap.OrderID, tok, nil); r.Status != http.StatusOK || json.Unmarshal(r.Body, &o) != nil {
		t.Fatalf("get order: %d %s", r.Status, r.Body)
	}
	if o.SalesTaxDto != q.SalesTaxDto || o.GrandTotalPaise != q.GrandTotalPaise || o.Items[0].HSN != "30049099" {
		t.Errorf("order tax %+v grand %d, want the quotation's %+v grand %d", o.SalesTaxDto, o.GrandTotalPaise, q.SalesTaxDto, q.GrandTotalPaise)
	}
}
