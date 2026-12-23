//go:build integration

// arch-test:no-timeout-needed — newHTTPFixtureAt → startWiredPostgresForHTTP uses context.WithTimeout(90s) internally;
// per-request HTTP uses t.Context(), and every wait below is bounded by waitFor.
//
// arch-test:no-synctest — the proof runs the real outbox forwarder and routers against a real Postgres; virtual time
// cannot model that.

// Apply credit plan 2 T7: a token is a receipt earmarked to its order. The receipt is recorded pending; the order takes
// it as its token by event (token_paid) and the money side holds it; once the order is packed and invoiced, the
// invoice's money step applies the held amount to the invoice. No route records a receipt until Task 13, so the
// receipt is recorded through the command the route will call.

package ports_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
	orderssubscribers "github.com/leadkart/leadkart-go/internal/orders/ports/subscribers"
)

// Task 7 review Minor 1, through the real outbox, forwarder, router and dead-letter replayer: the money side's hold is
// stuck (its gate closed, the delivery times out and is dead-lettered) while the order, which took the receipt as its
// token, is confirmed, packed and auto-invoiced, and the invoice's money step finds nothing held. The acceptance replayed
// after the invoice still applies the token, once: a second replay run finds the dead letter replayed already.
func TestHTTP_OrdersTokenAcceptedAfterTheInvoiceAppliesOnce(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	hold := orderssubscribers.HandlerHoldEarmark
	g := hosttest.NewGates(hold) // closed
	stack := hosttest.StartFulfilmentStackWith(t, f.Pool, hosttest.FulfilmentOptions{Wrap: g.Wrap, HandlerTimeout: time.Second})
	o := hosttest.NewTokenOrder(t, f, "token-late")
	const token = 30_000
	o.RecordToken(t, token)

	hosttest.WaitFor(t, "the order takes the receipt as its token", func() bool { return o.Read(t).State == "token_paid" })
	deadLetters := func() int { return messagingtest.DeadLetterCount(t.Context(), t, f.Pool, hold) }
	hosttest.WaitFor(t, "the hold is dead-lettered", func() bool { return deadLetters() == 1 })
	o.Post(t, "confirm", nil)
	hosttest.EnsureStockHeld(t, o.F, o.Owner.AccessToken, o.Path)
	o.Post(t, "pack", ordersports.PackOrderRequest{CarrierName: "BlueDart", BoxCount: 1, WeightGrams: 100})
	var dto ordersports.OrderDto
	hosttest.WaitFor(t, "the auto-invoice's receivable opens owing the whole invoice", func() bool {
		dto = o.Read(t)
		return dto.Receivable != nil && dto.Receivable.OutstandingPaise == dto.GrandTotalPaise
	})
	if dto.Token == nil || dto.Token.Earmark != "pending" || dto.Token.AppliedPaise != 0 {
		t.Fatalf("before the late acceptance the token is still pending: %+v", dto.Token)
	}

	g.Set(true, hold)
	replay := func() int {
		n, err := stack.Replayer.ReplayDueFor(t.Context(), time.Now().Add(24*time.Hour), 100, hold)
		if err != nil {
			t.Fatalf("replay: %v", err)
		}
		return n
	}
	if n := replay(); n != 1 {
		t.Fatalf("replayed %d dead letters of the hold, want 1", n)
	}
	hosttest.WaitFor(t, "the late acceptance applies the token to the invoice", func() bool {
		dto = o.Read(t)
		return dto.Receivable != nil && dto.Receivable.OutstandingPaise == dto.GrandTotalPaise-token && dto.Token != nil && dto.Token.Earmark == "applied"
	})
	if dto.Token.AppliedPaise != token {
		t.Fatalf("applied %d, want %d", dto.Token.AppliedPaise, token)
	}
	if n := replay(); n != 0 {
		t.Fatalf("a second replay run replayed %d, want 0", n)
	}
	if got := o.Read(t); got.Receivable.OutstandingPaise != got.GrandTotalPaise-token || got.Token.AppliedPaise != token {
		t.Fatalf("applied once: outstanding %d, applied %d", got.Receivable.OutstandingPaise, got.Token.AppliedPaise)
	}
}

func TestHTTP_OrdersTokenReceiptAppliedOnInvoice(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	hosttest.StartOrderEventStack(t, f.Pool)
	o := hosttest.NewTokenOrder(t, f, "token-receipt")
	const token = 30_000
	res := o.RecordToken(t, token)

	hosttest.WaitFor(t, "the order takes the receipt as its token and the money side holds it", func() bool {
		dto := o.Read(t)
		return dto.State == "token_paid" && dto.Token != nil && dto.Token.Earmark == "held"
	})
	if tk := o.Read(t).Token; tk.Kind != "receipt" || tk.ReceiptID != res.ReceiptID.String() || tk.Number != res.Number || tk.AmountPaise != token || tk.Applying {
		t.Fatalf("the order's token: %+v", tk)
	}
	o.Post(t, "confirm", nil)
	hosttest.EnsureStockHeld(t, o.F, o.Owner.AccessToken, o.Path)
	o.Post(t, "pack", ordersports.PackOrderRequest{CarrierName: "BlueDart", BoxCount: 1, WeightGrams: 100})
	// the order event stack runs no auto-invoice: the invoice is issued on its route, as the auto-invoice would
	o.Post(t, "invoice", nil)
	var dto ordersports.OrderDto
	hosttest.WaitFor(t, "the invoice's money step applies the token to the invoice", func() bool {
		dto = o.Read(t)
		return dto.Receivable != nil && dto.Receivable.OutstandingPaise == dto.GrandTotalPaise-token
	})
	if dto.State != "invoiced" {
		t.Fatalf("the order after the invoice: %s", dto.State)
	}
	if tk := dto.Token; tk == nil || tk.Earmark != "applied" || tk.AppliedPaise != token || tk.Applying || tk.Stalled || len(dto.StalledReceipts) != 0 {
		t.Fatalf("the order's token after the invoice: %+v", tk)
	}
	// final contract review I3: the order's receivable carries the credit applied to it and adds up on the wire
	rv := dto.Receivable
	if rv.AppliedInPaise != token || rv.AppliedOutPaise != 0 || rv.ReceivedPaise != 0 {
		t.Fatalf("the order's receivable: %+v, want the token applied in, nothing received", *rv)
	}
	if got := rv.BilledPaise - rv.ReceivedPaise - rv.CreditedPaise - rv.WrittenOffPaise + rv.ChargesPaise - rv.AppliedInPaise + rv.AppliedOutPaise; got != rv.OutstandingPaise {
		t.Fatalf("the order's receivable does not add up: %d, outstanding %d (%+v)", got, rv.OutstandingPaise, *rv)
	}
}

// receivableSettlementWire is the settlement of one ReceivableDto as the wire carries it: a field the answer leaves out
// is nil, so the test proves each is served, not only that it is zero.
type receivableSettlementWire struct {
	DocumentID                 string `json:"document_id"`
	OutstandingPaise           *int64 `json:"outstanding_paise"`
	AppliedInPaise             *int64 `json:"applied_in_paise"`
	AppliedOutPaise            *int64 `json:"applied_out_paise"`
	CustomerCreditToApplyPaise *int64 `json:"customer_credit_to_apply_paise"`
}

// Plan 2 Task 11 fix round (review I1, I2): an invoice with its token applied answers the same settlement on the single
// read and on the list: the credit applied to it, its own credit used elsewhere (none), the stored outstanding net of
// both, and its customer's credit not applied yet (an advance recorded on account after the invoice), which the web's
// "credit not applied" note on the due lists reads.
func TestHTTP_Receivables_AnInvoiceAnswersItsAppliedCreditAndTheCreditToApply(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	hosttest.StartOrderEventStack(t, f.Pool)
	o := hosttest.NewTokenOrder(t, f, "receivable-settlement")
	const token, advance = 30_000, 5_000
	o.RecordToken(t, token)
	hosttest.WaitFor(t, "the money side holds the token", func() bool {
		dto := o.Read(t)
		return dto.State == "token_paid" && dto.Token != nil && dto.Token.Earmark == "held"
	})
	o.Post(t, "confirm", nil)
	hosttest.EnsureStockHeld(t, o.F, o.Owner.AccessToken, o.Path)
	o.Post(t, "pack", ordersports.PackOrderRequest{CarrierName: "BlueDart", BoxCount: 1, WeightGrams: 100})
	o.Post(t, "invoice", nil)
	var order ordersports.OrderDto
	hosttest.WaitFor(t, "the token is applied to the invoice", func() bool {
		order = o.Read(t)
		return order.Receivable != nil && order.Receivable.OutstandingPaise == order.GrandTotalPaise-token
	})
	o.RecordReceipt(t, advance, "")

	want := receivableSettlementWire{DocumentID: order.InvoiceID}
	owed, applied, none, toApply := order.GrandTotalPaise-token, int64(token), int64(0), int64(advance)
	want.OutstandingPaise, want.AppliedInPaise, want.AppliedOutPaise, want.CustomerCreditToApplyPaise = &owed, &applied, &none, &toApply
	show := func(w receivableSettlementWire) string {
		v := func(p *int64) string {
			if p == nil {
				return "absent"
			}
			return strconv.FormatInt(*p, 10)
		}
		return fmt.Sprintf("{%s outstanding %s applied in %s applied out %s to apply %s}", w.DocumentID, v(w.OutstandingPaise),
			v(w.AppliedInPaise), v(w.AppliedOutPaise), v(w.CustomerCreditToApplyPaise))
	}

	r := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/receivables/"+order.InvoiceID, o.Owner.AccessToken, nil)
	var one receivableSettlementWire
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &one) != nil {
		t.Fatalf("read the receivable: %d %s", r.Status, r.Body)
	}
	if show(one) != show(want) {
		t.Errorf("single read: got %s, want %s", show(one), show(want))
	}

	r = f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/receivables", o.Owner.AccessToken, nil)
	var page struct {
		Items []receivableSettlementWire `json:"items"`
	}
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &page) != nil {
		t.Fatalf("list the receivables: %d %s", r.Status, r.Body)
	}
	if len(page.Items) != 1 || show(page.Items[0]) != show(want) {
		rows := make([]string, 0, len(page.Items))
		for _, it := range page.Items {
			rows = append(rows, show(it))
		}
		t.Errorf("list: got %v, want [%s]", rows, show(want))
	}
}

// customerAccountWire is the credit position of one CustomerAccountDto as the wire carries it: a field the answer leaves
// out is nil, so the test proves it is served, not only that it is zero.
type customerAccountWire struct {
	ExposurePaise      *int64 `json:"exposure_paise"`
	CreditToApplyPaise *int64 `json:"credit_to_apply_paise"`
	OverduePaise       *int64 `json:"overdue_paise"`
	State              string `json:"state"`
}

// Plan 2 Task 12: the single account read answers the credit to apply, and its exposure is net of it. A customer with
// no bills and no unbilled order (the order waits for its token) holding an advance of 5,000 on account reads a credit
// to apply of 5,000 and an exposure of −5,000.
func TestHTTP_CustomerAccount_AnswersTheCreditToApplyAndTheNetExposure(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	o := hosttest.NewTokenOrder(t, f, "account-credit")
	const advance = 5_000
	o.RecordReceipt(t, advance, "")

	r := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/customer-accounts/"+o.Lead, o.Owner.AccessToken, nil)
	var got customerAccountWire
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &got) != nil {
		t.Fatalf("read the account: %d %s", r.Status, r.Body)
	}
	if got.CreditToApplyPaise == nil || *got.CreditToApplyPaise != advance || got.ExposurePaise == nil || *got.ExposurePaise != -advance ||
		got.OverduePaise == nil || *got.OverduePaise != 0 || got.State != "ok" {
		t.Errorf("account: %s, want credit_to_apply_paise %d, exposure_paise %d, overdue_paise 0, state ok", r.Body, advance, -advance)
	}
}
