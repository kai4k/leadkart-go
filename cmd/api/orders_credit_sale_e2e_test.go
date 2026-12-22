//go:build integration

// arch-test:no-timeout-needed — newE2EFixtureAt → startWiredPostgresForHTTP uses context.WithTimeout(90s) internally;
// per-request HTTP uses t.Context() and every wait is bounded by waitFor.

// W1 sales rules: a sale from quotation to invoice on credit, the advance a company may ask first and its waiver.

package main

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// percentAdvance stores a company that asks a quarter of the order in advance and answers what that is of the order.
func percentAdvance(t *testing.T, o tokenOrder) int64 {
	t.Helper()
	payment := commercepolicy.Payment{AdvanceMode: commercepolicy.AdvancePercent, AdvanceValue: 2_500}
	storeOrdersPolicy(t, o.f, o.owner.TenantID, func(p *commercepolicy.Policy) {
		p.Payment.AdvanceMode, p.Payment.AdvanceValue = payment.AdvanceMode, payment.AdvanceValue
	})
	return commercepolicy.AdvanceRequiredPaise(payment, o.read(t).GrandTotalPaise)
}

func (o tokenOrder) receiptRequest(t *testing.T, amount int64) ordersports.RecordReceiptRequest {
	t.Helper()
	return ordersports.RecordReceiptRequest{
		CustomerLeadID: o.lead, AmountPaise: amount, Method: "upi", Reference: "UTR-" + uuid.NewString(),
		ReceivedOn: businessToday(), OrderID: o.orderID,
	}
}

func TestE2E_CreditSale_QuoteToInvoiceWithoutAToken(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "creditsale")
	tok := owner.AccessToken
	startOrderEventStack(t, f.Pool)
	productID := invCreateProduct(t, f, tok, "CS-1", nil)
	now := time.Now().UTC()
	add := invAddBatch(t, f, tok, productID, "LOT-CS-1", expiry.MonthEnd(now.Year(), now.Month()+6), map[string]any{"initial_quantity": 20})
	if add.status != http.StatusCreated {
		t.Fatalf("add batch: %d %s", add.status, add.body)
	}
	batchID, _ := invObj(t, add.body)["batch_id"].(string)
	q := f.authedJSON(t, http.MethodPost, "/api/v1/orders/quotations", tok, ordersports.CreateQuotationRequest{
		CustomerLeadID: f.leadFor(t, tok), Items: []ordersports.QuotationLineRequest{{ProductID: productID, Quantity: 10}},
	})
	var quote ordersports.CreateQuotationResponse
	if q.status != http.StatusCreated || json.Unmarshal(q.body, &quote) != nil {
		t.Fatalf("create quotation: %d %s", q.status, q.body)
	}
	a := f.authedJSON(t, http.MethodPost, "/api/v1/orders/quotations/"+quote.QuotationID+"/approve", tok, nil)
	var approved ordersports.ApproveQuotationResponse
	if a.status != http.StatusOK || json.Unmarshal(a.body, &approved) != nil {
		t.Fatalf("approve: %d %s", a.status, a.body)
	}
	o := tokenOrder{f: f, owner: owner, orderID: approved.OrderID, path: "/api/v1/orders/orders/" + approved.OrderID}

	o.post(t, "confirm", nil)
	waitFor(t, "the confirmed order reserves its stock", func() bool {
		r, _ := invObj(t, f.authedJSON(t, http.MethodGet, "/api/v1/inventory/batches/"+batchID, tok, nil).body)["quantity_reserved"].(float64)
		return r == 10
	})
	ensureStockHeld(t, o.f, o.owner.AccessToken, o.path)
	o.post(t, "pack", ordersports.PackOrderRequest{CarrierName: "BlueDart", BoxCount: 1, WeightGrams: 100})
	o.post(t, "invoice", nil)
	waitForReceivableOpen(t, f, tok, o.path)

	got := o.read(t)
	if owed := receivableOf(t, f, tok, got.InvoiceID).OutstandingPaise; owed != got.GrandTotalPaise {
		t.Fatalf("the invoice owes %d, want the whole grand total %d", owed, got.GrandTotalPaise)
	}
	if got.Token != nil {
		t.Fatalf("the order carries a token: %+v", got.Token)
	}
}

func TestE2E_CreditSale_PercentAdvanceFlow(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	o := newTokenOrder(t, f, "percent-advance")
	startOrderEventStack(t, f.Pool)
	due := percentAdvance(t, o)
	tok := o.owner.AccessToken

	r := f.authedJSON(t, http.MethodPost, receiptsPath, tok, o.receiptRequest(t, due-1))
	var short struct {
		Errors        map[string][]string `json:"errors"`
		RequiredPaise int64               `json:"required_paise"`
	}
	if r.status != http.StatusUnprocessableEntity || json.Unmarshal(r.body, &short) != nil ||
		len(short.Errors["amount_paise"]) != 1 || short.Errors["amount_paise"][0] != "below_advance" || short.RequiredPaise != due {
		t.Fatalf("a token below the advance: %d %s, want 422 below_advance required %d", r.status, r.body, due)
	}

	recordReceipt(t, f, tok, o.receiptRequest(t, due))
	waitFor(t, "the order takes the receipt as its token", func() bool { return o.read(t).State == "token_paid" })
	o.post(t, "confirm", nil)

	got := o.read(t)
	if got.State != "confirmed" || got.Advance == nil || got.Advance.RequiredPaise != due || got.Advance.PaidPaise != due || !got.Advance.Met || got.Advance.Waived {
		t.Fatalf("after the confirm: state %s advance %+v, want %d paid in full", got.State, got.Advance, due)
	}
}

func TestE2E_CreditSale_OverrideWaivesTheAdvance(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	o := newTokenOrder(t, f, "waived-advance")
	due := percentAdvance(t, o)

	o.post(t, "confirm", ordersports.ConfirmOrderRequest{CreditOverrideReason: "long-standing customer"})

	got := o.read(t)
	if got.State != "confirmed" || got.Advance == nil || !got.Advance.Waived || !got.Advance.Met || got.Advance.RequiredPaise != due || got.Advance.PaidPaise != 0 {
		t.Fatalf("the waived confirm: state %s advance %+v, want required %d waived", got.State, got.Advance, due)
	}
}

func TestE2E_CreditSale_WritesReplayOnce(t *testing.T) {
	t.Parallel()
	f, _ := newE2EChainFixture(t, nil) // the public chain: it holds the X-Command-Id replay
	o := newTokenOrder(t, f, "credit-replay")
	startOrderEventStack(t, f.Pool)
	tok := o.owner.AccessToken
	twice := func(what, path string, body any, want int) {
		t.Helper()
		hdr := map[string]string{"X-Forwarded-For": "198.51.100.77", "X-Command-Id": uuid.NewString()}
		first := f.doWithHeaders(t, http.MethodPost, path, tok, body, hdr)
		again := f.doWithHeaders(t, http.MethodPost, path, tok, body, hdr)
		if first.status != want || again.status != want || string(first.body) != string(again.body) || again.header.Get("X-Idempotent-Replay") != "true" {
			t.Fatalf("%s twice: %d %s then %d %s, want the first answer again", what, first.status, first.body, again.status, again.body)
		}
	}

	twice("receipt", receiptsPath, o.receiptRequest(t, 5_000), http.StatusCreated)
	waitFor(t, "the order takes the receipt as its token", func() bool { return o.read(t).State == "token_paid" })
	list := f.authedJSON(t, http.MethodGet, receiptsPath+"?order_id="+o.orderID, tok, nil)
	var receipts ordersports.ListReceiptsResponse
	if list.status != http.StatusOK || json.Unmarshal(list.body, &receipts) != nil || len(receipts.Items) != 1 {
		t.Fatalf("the order's receipts: %d %s, want one", list.status, list.body)
	}

	twice("confirm", o.path+"/confirm", nil, http.StatusOK)
	if state := o.read(t).State; state != "confirmed" {
		t.Fatalf("state %s, want confirmed", state)
	}
}
