//go:build integration

package hosttest

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// listFixture seeds a company with 3 quotations (two draft, one approved + its order).
type listFixture struct {
	QuoteIDs []string // oldest first
	OrderID  string
	Lead     string // the customer of quoteIDs[0]
}

func SeedOrdersList(t *testing.T, f HTTPFixture, tok string) listFixture {
	t.Helper()
	var out listFixture
	for i := range 3 {
		lead := f.LeadFor(t, tok)
		if i == 0 {
			out.Lead = lead
		}
		resp := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/quotations", tok, ordersports.CreateQuotationRequest{
			CustomerLeadID: lead, Items: OrdersSampleItems(t, f, tok),
		})
		if resp.Status != http.StatusCreated {
			t.Fatalf("create quotation: %d %s", resp.Status, resp.Body)
		}
		var c ordersports.CreateQuotationResponse
		if err := json.Unmarshal(resp.Body, &c); err != nil {
			t.Fatalf("decode: %v", err)
		}
		out.QuoteIDs = append(out.QuoteIDs, c.QuotationID)
		time.Sleep(5 * time.Millisecond) // distinct created_at // arch-test:wait-justified — created_at must differ between rows; the order of the list is the assertion
	}
	resp := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/quotations/"+out.QuoteIDs[2]+"/approve", tok, nil)
	if resp.Status != http.StatusOK {
		t.Fatalf("approve: %d %s", resp.Status, resp.Body)
	}
	var ap ordersports.ApproveQuotationResponse
	if err := json.Unmarshal(resp.Body, &ap); err != nil {
		t.Fatalf("decode: %v", err)
	}
	out.OrderID = ap.OrderID
	return out
}

func ListQuotations(t *testing.T, f HTTPFixture, tok, qs string, hdr map[string]string) (int, ordersports.ListQuotationsResponse, []byte) {
	t.Helper()
	r := f.DoWithHeaders(t, http.MethodGet, "/api/v1/orders/quotations"+qs, tok, nil, hdr)
	var out ordersports.ListQuotationsResponse
	if r.Status == http.StatusOK {
		if err := json.Unmarshal(r.Body, &out); err != nil {
			t.Fatalf("decode quotations: %v %s", err, r.Body)
		}
	}
	return r.Status, out, r.Body
}

func ListOrders(t *testing.T, f HTTPFixture, tok, qs string, hdr map[string]string) (int, ordersports.ListOrdersResponse, []byte) {
	t.Helper()
	r := f.DoWithHeaders(t, http.MethodGet, "/api/v1/orders/orders"+qs, tok, nil, hdr)
	var out ordersports.ListOrdersResponse
	if r.Status == http.StatusOK {
		if err := json.Unmarshal(r.Body, &out); err != nil {
			t.Fatalf("decode orders: %v %s", err, r.Body)
		}
	}
	return r.Status, out, r.Body
}
