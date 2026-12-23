//go:build integration

package hosttest

import (
	"encoding/json"
	"net/http"
	"testing"

	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// order approves a fresh quotation of the rep's customer, undiscounted, and returns its order id.
func (w approvalsWorld) Order(t *testing.T, quantity int32) string {
	t.Helper()
	r := w.F.AuthedJSON(t, http.MethodPost, w.Quotes, w.RepTok, ordersports.CreateQuotationRequest{
		CustomerLeadID: w.Customer, Items: []ordersports.QuotationLineRequest{{ProductID: w.Product, Quantity: quantity}},
	})
	var c ordersports.CreateQuotationResponse
	if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &c) != nil {
		t.Fatalf("create quotation: %d %s", r.Status, r.Body)
	}
	r = w.F.AuthedJSON(t, http.MethodPost, w.Quotes+"/"+c.QuotationID+"/approve", w.Owner.AccessToken, nil)
	var ap ordersports.ApproveQuotationResponse
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &ap) != nil {
		t.Fatalf("approve: %d %s", r.Status, r.Body)
	}
	return ap.OrderID
}
