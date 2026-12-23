//go:build integration

// arch-test:no-timeout-needed — newHTTPFixtureAt → startWiredPostgresForHTTP uses context.WithTimeout(90s) internally;
// per-request HTTP uses t.Context() and every wait is bounded by waitFor.

// W1 sales rules: a sale from quotation to invoice on credit, the advance a company may ask first and its waiver.

package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// percentAdvance stores a company that asks a quarter of the order in advance and answers what that is of the order.
func percentAdvance(t *testing.T, o hosttest.TokenOrder) int64 {
	t.Helper()
	payment := commercepolicy.Payment{AdvanceMode: commercepolicy.AdvancePercent, AdvanceValue: 2_500}
	hosttest.StoreOrdersPolicy(t, o.F, o.Owner.TenantID, func(p *commercepolicy.Policy) {
		p.Payment.AdvanceMode, p.Payment.AdvanceValue = payment.AdvanceMode, payment.AdvanceValue
	})
	return commercepolicy.AdvanceRequiredPaise(payment, o.Read(t).GrandTotalPaise)
}

func TestHTTP_CreditSale_QuoteToInvoiceWithoutAToken(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "creditsale")
	tok := owner.AccessToken
	hosttest.StartOrderEventStack(t, f.Pool)
	productID := hosttest.InvCreateProduct(t, f, tok, "CS-1", nil)
	now := time.Now().UTC()
	add := hosttest.InvAddBatch(t, f, tok, productID, "LOT-CS-1", expiry.MonthEnd(now.Year(), now.Month()+6), map[string]any{"initial_quantity": 20})
	if add.Status != http.StatusCreated {
		t.Fatalf("add batch: %d %s", add.Status, add.Body)
	}
	batchID, _ := hosttest.InvObj(t, add.Body)["batch_id"].(string)
	q := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/quotations", tok, ordersports.CreateQuotationRequest{
		CustomerLeadID: f.LeadFor(t, tok), Items: []ordersports.QuotationLineRequest{{ProductID: productID, Quantity: 10}},
	})
	var quote ordersports.CreateQuotationResponse
	if q.Status != http.StatusCreated || json.Unmarshal(q.Body, &quote) != nil {
		t.Fatalf("create quotation: %d %s", q.Status, q.Body)
	}
	a := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/quotations/"+quote.QuotationID+"/approve", tok, nil)
	var approved ordersports.ApproveQuotationResponse
	if a.Status != http.StatusOK || json.Unmarshal(a.Body, &approved) != nil {
		t.Fatalf("approve: %d %s", a.Status, a.Body)
	}
	o := hosttest.TokenOrder{F: f, Owner: owner, OrderID: approved.OrderID, Path: "/api/v1/orders/orders/" + approved.OrderID}

	o.Post(t, "confirm", nil)
	hosttest.WaitFor(t, "the confirmed order reserves its stock", func() bool {
		r, _ := hosttest.InvObj(t, f.AuthedJSON(t, http.MethodGet, "/api/v1/inventory/batches/"+batchID, tok, nil).Body)["quantity_reserved"].(float64)
		return r == 10
	})
	hosttest.EnsureStockHeld(t, o.F, o.Owner.AccessToken, o.Path)
	o.Post(t, "pack", ordersports.PackOrderRequest{CarrierName: "BlueDart", BoxCount: 1, WeightGrams: 100})
	o.Post(t, "invoice", nil)
	hosttest.WaitForReceivableOpen(t, f, tok, o.Path)

	got := o.Read(t)
	if owed := hosttest.ReceivableOf(t, f, tok, got.InvoiceID).OutstandingPaise; owed != got.GrandTotalPaise {
		t.Fatalf("the invoice owes %d, want the whole grand total %d", owed, got.GrandTotalPaise)
	}
	if got.Token != nil {
		t.Fatalf("the order carries a token: %+v", got.Token)
	}
}

func TestHTTP_CreditSale_PercentAdvanceFlow(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	o := hosttest.NewTokenOrder(t, f, "percent-advance")
	hosttest.StartOrderEventStack(t, f.Pool)
	due := percentAdvance(t, o)
	tok := o.Owner.AccessToken

	r := f.AuthedJSON(t, http.MethodPost, hosttest.ReceiptsPath, tok, o.ReceiptRequest(t, due-1))
	var short struct {
		Errors        map[string][]string `json:"errors"`
		RequiredPaise int64               `json:"required_paise"`
	}
	if r.Status != http.StatusUnprocessableEntity || json.Unmarshal(r.Body, &short) != nil ||
		len(short.Errors["amount_paise"]) != 1 || short.Errors["amount_paise"][0] != "below_advance" || short.RequiredPaise != due {
		t.Fatalf("a token below the advance: %d %s, want 422 below_advance required %d", r.Status, r.Body, due)
	}

	hosttest.RecordReceipt(t, f, tok, o.ReceiptRequest(t, due))
	hosttest.WaitFor(t, "the order takes the receipt as its token", func() bool { return o.Read(t).State == "token_paid" })
	o.Post(t, "confirm", nil)

	got := o.Read(t)
	if got.State != "confirmed" || got.Advance == nil || got.Advance.RequiredPaise != due || got.Advance.PaidPaise != due || !got.Advance.Met || got.Advance.Waived {
		t.Fatalf("after the confirm: state %s advance %+v, want %d paid in full", got.State, got.Advance, due)
	}
}

func TestHTTP_CreditSale_OverrideWaivesTheAdvance(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	o := hosttest.NewTokenOrder(t, f, "waived-advance")
	due := percentAdvance(t, o)

	o.Post(t, "confirm", ordersports.ConfirmOrderRequest{CreditOverrideReason: "long-standing customer"})

	got := o.Read(t)
	if got.State != "confirmed" || got.Advance == nil || !got.Advance.Waived || !got.Advance.Met || got.Advance.RequiredPaise != due || got.Advance.PaidPaise != 0 {
		t.Fatalf("the waived confirm: state %s advance %+v, want required %d waived", got.State, got.Advance, due)
	}
}

func TestHTTP_CreditSale_WritesReplayOnce(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewHTTPChainFixture(t, nil) // the public chain: it holds the X-Command-Id replay
	o := hosttest.NewTokenOrder(t, f, "credit-replay")
	hosttest.StartOrderEventStack(t, f.Pool)
	tok := o.Owner.AccessToken
	twice := func(what, path string, body any, want int) {
		t.Helper()
		hdr := map[string]string{"X-Forwarded-For": "198.51.100.77", "X-Command-Id": uuid.NewString()}
		first := f.DoWithHeaders(t, http.MethodPost, path, tok, body, hdr)
		again := f.DoWithHeaders(t, http.MethodPost, path, tok, body, hdr)
		if first.Status != want || again.Status != want || string(first.Body) != string(again.Body) || again.Header.Get("X-Idempotent-Replay") != "true" {
			t.Fatalf("%s twice: %d %s then %d %s, want the first answer again", what, first.Status, first.Body, again.Status, again.Body)
		}
	}

	twice("receipt", hosttest.ReceiptsPath, o.ReceiptRequest(t, 5_000), http.StatusCreated)
	hosttest.WaitFor(t, "the order takes the receipt as its token", func() bool { return o.Read(t).State == "token_paid" })
	list := f.AuthedJSON(t, http.MethodGet, hosttest.ReceiptsPath+"?order_id="+o.OrderID, tok, nil)
	var receipts ordersports.ListReceiptsResponse
	if list.Status != http.StatusOK || json.Unmarshal(list.Body, &receipts) != nil || len(receipts.Items) != 1 {
		t.Fatalf("the order's receipts: %d %s, want one", list.Status, list.Body)
	}

	twice("confirm", o.Path+"/confirm", nil, http.StatusOK)
	if state := o.Read(t).State; state != "confirmed" {
		t.Fatalf("state %s, want confirmed", state)
	}
}
