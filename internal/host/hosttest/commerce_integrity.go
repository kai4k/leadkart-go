//go:build integration

package hosttest

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	invports "github.com/leadkart/leadkart-go/internal/inventory/ports"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// errorCode returns the `error` field of a JSON error body.
func ErrorCode(t *testing.T, body []byte) string {
	t.Helper()
	var e struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &e); err != nil {
		t.Fatalf("decode error body %q: %v", body, err)
	}
	return e.Error
}

// ordersApprovedOrder creates + approves a quotation and returns the order path.
func OrdersApprovedOrder(t *testing.T, f HTTPFixture, tok string) string {
	t.Helper()
	resp := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/quotations", tok, ordersports.CreateQuotationRequest{
		CustomerLeadID: f.LeadFor(t, tok), Items: OrdersSampleItems(t, f, tok),
	})
	if resp.Status != http.StatusCreated {
		t.Fatalf("create quotation: status %d body %s", resp.Status, resp.Body)
	}
	var created ordersports.CreateQuotationResponse
	if err := json.Unmarshal(resp.Body, &created); err != nil {
		t.Fatalf("decode: %v", err)
	}
	resp = f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/quotations/"+created.QuotationID+"/approve", tok, nil)
	if resp.Status != http.StatusOK {
		t.Fatalf("approve: status %d body %s", resp.Status, resp.Body)
	}
	var approved ordersports.ApproveQuotationResponse
	if err := json.Unmarshal(resp.Body, &approved); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return "/api/v1/orders/orders/" + approved.OrderID
}

// ordersTokenPaidOrder returns the path of an order in token_paid: its token a receipt for it, taken by the order.
func OrdersTokenPaidOrder(t *testing.T, f HTTPFixture, tok string) string {
	t.Helper()
	orderPath := OrdersApprovedOrder(t, f, tok)
	PayToken(t, f, tok, strings.TrimPrefix(orderPath, "/api/v1/orders/orders/"), 25000)
	return orderPath
}

// ordersConfirmedOrder returns the path of an order in confirmed.
func OrdersConfirmedOrder(t *testing.T, f HTTPFixture, tok string) string {
	t.Helper()
	orderPath := OrdersTokenPaidOrder(t, f, tok)
	resp := f.AuthedJSON(t, http.MethodPost, orderPath+"/confirm", tok, nil)
	if resp.Status != http.StatusOK {
		t.Fatalf("confirm: status %d body %s", resp.Status, resp.Body)
	}
	EnsureStockHeld(t, f, tok, orderPath)
	return orderPath
}

func OrdersState(t *testing.T, f HTTPFixture, tok, orderPath string) string {
	t.Helper()
	resp := f.AuthedJSON(t, http.MethodGet, orderPath, tok, nil)
	var ord ordersports.OrderDto
	if err := json.Unmarshal(resp.Body, &ord); err != nil {
		t.Fatalf("decode order: %v", err)
	}
	return ord.State
}

// invProductWithBatch creates a product and one live batch; returns both ids.
func InvProductWithBatch(t *testing.T, f HTTPFixture, tok, sku string) (productID, batchID string) {
	t.Helper()
	resp := f.AuthedJSON(t, http.MethodPost, "/api/v1/inventory/products", tok, invports.CreateProductRequest{
		SKU: sku, Name: "Product " + sku, DosageForm: "tablet", PackSize: "10x10", HSNCode: "30049099",
		GSTRateID: HTTPRate(t, f, tok, 500),
	})
	if resp.Status != http.StatusCreated {
		t.Fatalf("create product: status %d body %s", resp.Status, resp.Body)
	}
	var p invports.CreateProductResponse
	if err := json.Unmarshal(resp.Body, &p); err != nil {
		t.Fatalf("decode: %v", err)
	}
	resp = f.AuthedJSON(t, http.MethodPost, "/api/v1/inventory/products/"+p.ProductID+"/batches", tok, invports.AddBatchRequest{
		BatchNumber: "B-" + sku, ManufactureDate: time.Now().AddDate(0, -3, 0), ExpiryMonth: expiry.PrintedMonth(time.Now().AddDate(2, 0, 0)),
		ManufacturerName: "Acme", ManufacturingLicenceNumber: "ML-1", MRPPaise: 25000, PurchasePricePaise: 18000,
	})
	if resp.Status != http.StatusCreated {
		t.Fatalf("add batch: status %d body %s", resp.Status, resp.Body)
	}
	var b invports.AddBatchResponse
	if err := json.Unmarshal(resp.Body, &b); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return p.ProductID, b.BatchID
}

// ordersInvoicedOrder returns the path of an order in invoiced (grand total
// 106200: ordersSampleItems).
func OrdersInvoicedOrder(t *testing.T, f HTTPFixture, tok string) string {
	t.Helper()
	orderPath := OrdersConfirmedOrder(t, f, tok)
	resp := f.AuthedJSON(t, http.MethodPost, orderPath+"/pack", tok,
		ordersports.PackOrderRequest{CarrierName: "BlueDart", BoxCount: 1, WeightGrams: 100})
	if resp.Status != http.StatusOK {
		t.Fatalf("pack: status %d body %s", resp.Status, resp.Body)
	}
	resp = f.AuthedJSON(t, http.MethodPost, orderPath+"/invoice", tok, nil)
	if resp.Status != http.StatusOK {
		t.Fatalf("invoice: status %d body %s", resp.Status, resp.Body)
	}
	waitForInvoiceReceivable(t, f, tok, orderPath)
	return orderPath
}

// waitForInvoiceReceivable waits until the order's invoice is owed: the receivable opens by orders.invoice_issued.v1 in a
// money transaction a moment after the issue (apply credit plan 2 T3), so it runs the order event stack (which carries
// that step) and polls the receivable read.
func waitForInvoiceReceivable(t *testing.T, f HTTPFixture, tok, orderPath string) {
	t.Helper()
	StartOrderEventStack(t, f.Pool)
	WaitForReceivableOpen(t, f, tok, orderPath)
}

// waitForReceivableOpen waits for the order's invoice's receivable to open, on a stack the caller runs (an order cancel
// of an invoiced order waits for it too: 409 receivable_opening before).
func WaitForReceivableOpen(t *testing.T, f HTTPFixture, tok, orderPath string) {
	t.Helper()
	r := f.AuthedJSON(t, http.MethodGet, orderPath+"/invoice", tok, nil)
	var inv struct {
		ID string `json:"id"`
	}
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &inv) != nil || inv.ID == "" {
		t.Fatalf("read the invoice: %d %s", r.Status, r.Body)
	}
	WaitFor(t, "the invoice's receivable opens", func() bool {
		return f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/receivables/"+inv.ID, tok, nil).Status == http.StatusOK
	})
}

func OrdersPaymentCount(t *testing.T, f HTTPFixture, tok, orderPath string) int {
	t.Helper()
	resp := f.AuthedJSON(t, http.MethodGet, orderPath+"/payments", tok, nil)
	var pays ordersports.ListPaymentsResponse
	if err := json.Unmarshal(resp.Body, &pays); err != nil {
		t.Fatalf("decode payments: %v", err)
	}
	return len(pays.Payments)
}

// creditLine is a credit-note request of taxable value on the invoice's first line.
func CreditLine(reason string, taxable int64) ordersports.MintCreditNoteRequest {
	return ordersports.MintCreditNoteRequest{Reason: reason, Lines: []ordersports.MintCreditNoteLineRequest{{Line: 0, TaxableValuePaise: taxable}}}
}
