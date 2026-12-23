//go:build integration

// arch-test:no-timeout-needed — newHTTPFixtureAt → startWiredPostgresForHTTP uses context.WithTimeout(90s) internally;
// per-request HTTP uses t.Context(), and every wait below is bounded by waitFor.
//
// arch-test:no-synctest — the proof runs the real outbox forwarder and routers against a real Postgres; virtual time
// cannot model that.

// Apply credit plan 2 T10: an order cancelled with money on it. The cancel asks the person what the money does (never a
// default), and the cancel's settlement moves it by event, under the customer's money lock, recording the outcome on the
// order's cancellation.

package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// A token receipt of 30,000 held for the order. A cancel without a money choice is 422 (errors.money required); with the
// choice to refund (NEFT, today) it cancels, the order's cancellation reads refund, and the settlement settles it: the
// receipt's money is refunded by an RFD naming the order, and the cancellation reads settled with 30,000 refunded.
func TestHTTP_OrdersCancelWithMoney(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	hosttest.StartFulfilmentStack(t, f.Pool)
	o := hosttest.NewTokenOrder(t, f, "cancel-money")
	token := o.RecordToken(t, 30_000)
	hosttest.WaitFor(t, "the order holds the token", func() bool {
		dto := o.Read(t)
		return dto.State == "token_paid" && dto.Token != nil && dto.Token.Earmark == "held"
	})

	cancel := func(body ordersports.CancelOrderRequest) hosttest.HttpResp {
		return o.F.AuthedJSON(t, http.MethodPost, o.Path+"/cancel", o.Owner.AccessToken, body)
	}
	r := cancel(ordersports.CancelOrderRequest{Reason: "customer withdrew"})
	if r.Status != http.StatusUnprocessableEntity || hosttest.ErrorCode(t, r.Body) != "validation_failed" {
		t.Fatalf("a cancel without a money choice: %d %s; want 422 validation_failed", r.Status, r.Body)
	}
	var problem struct {
		Errors map[string][]string `json:"errors"`
	}
	if err := json.Unmarshal(r.Body, &problem); err != nil || len(problem.Errors["money"]) != 1 || problem.Errors["money"][0] != "required" {
		t.Fatalf("errors.money: %s", r.Body)
	}
	if got := o.Read(t).State; got != "token_paid" {
		t.Fatalf("the refused cancel moved the order to %s", got)
	}

	today := expiry.BusinessDay(time.Now(), 330)
	reference := "UTR-" + uuid.NewString()[:8]
	r = cancel(ordersports.CancelOrderRequest{Reason: "customer withdrew", Money: "refund",
		Refund: &ordersports.RefundInstruction{Method: "neft", Reference: reference, RefundedOn: today.Format(time.DateOnly)}})
	var answered ordersports.OrderDto
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &answered) != nil {
		t.Fatalf("cancel with refund: %d %s", r.Status, r.Body)
	}
	if answered.State != "cancelled" || answered.Cancellation == nil || answered.Cancellation.Money != "refund" {
		t.Fatalf("the cancel's answer: %+v", answered.Cancellation)
	}

	var settled *ordersports.CancellationDto
	hosttest.WaitFor(t, "the cancel's settlement settles", func() bool {
		settled = o.Read(t).Cancellation
		return settled != nil && settled.Settlement == "settled"
	})
	if settled.RefundedPaise != 30_000 || settled.KeptPaise != 0 || settled.FailureReason != "" || settled.Stalled {
		t.Fatalf("settlement: %+v; want 30,000 refunded", settled)
	}
	pool := f.Pool
	refunds, err := ordersadapters.NewAdvanceRefundRepository(pool, pg.NewTransactor(pool)).ListByReceipt(
		tenancy.WithID(t.Context(), tenancy.ID(o.Owner.TenantID)), tenancy.ID(o.Owner.TenantID), receipt.ID(token.ReceiptID))
	if err != nil || len(refunds) != 1 {
		t.Fatalf("the receipt's refunds: %v %d; want one", err, len(refunds))
	}
	if rf := refunds[0]; rf.AmountPaise() != 30_000 || rf.OrderID() != o.OrderID || rf.Reference() != reference || len(rf.Number()) < 4 || rf.Number()[:4] != "RFD-" {
		t.Fatalf("the RFD: %s %d order %s ref %s", rf.Number(), rf.AmountPaise(), rf.OrderID(), rf.Reference())
	}
}

// M2 and ruling C2 on the wire: an order with nothing on it cancels without a money choice (200), and its settlement
// settles with nothing to keep or refund. Before that, a refund whose reference another payment of the company has
// already is refused (409 payment_duplicate_reference) and nothing is cancelled.
func TestHTTP_OrdersCancelWithNothingOnIt(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	hosttest.StartFulfilmentStack(t, f.Pool)
	o := hosttest.NewTokenOrder(t, f, "cancel-nothing")

	_, otherID := f.QuoteAndOrder(t, o.Owner.AccessToken, o.Lead)
	reference := "UTR-" + uuid.NewString()[:8]
	// another order's payment holds the reference, reached by the routes: a cheque of 25,000 clears on the other order,
	// then a refund of it by the reference (within the refund's cap: the money paid on that order)
	hosttest.ClearedChequeOn(t, f, o.Owner.AccessToken, o.Lead, otherID, 25_000)
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/orders/"+otherID+"/payments", o.Owner.AccessToken,
		ordersports.RecordPaymentRequest{Kind: "refund", Method: "neft", AmountPaise: 25_000, ExternalReference: reference}); r.Status != http.StatusCreated {
		t.Fatalf("another order's refund by the reference: %d %s; want 201", r.Status, r.Body)
	}
	cancel := func(body ordersports.CancelOrderRequest) hosttest.HttpResp {
		return o.F.AuthedJSON(t, http.MethodPost, o.Path+"/cancel", o.Owner.AccessToken, body)
	}
	r := cancel(ordersports.CancelOrderRequest{Reason: "customer withdrew", Money: "refund",
		Refund: &ordersports.RefundInstruction{Method: "neft", Reference: reference, RefundedOn: expiry.BusinessDay(time.Now(), 330).Format(time.DateOnly)}})
	if r.Status != http.StatusConflict || hosttest.ErrorCode(t, r.Body) != "payment_duplicate_reference" {
		t.Fatalf("a refund by a taken reference: %d %s; want 409 payment_duplicate_reference", r.Status, r.Body)
	}
	if got := o.Read(t).State; got != "quotation_approved" {
		t.Fatalf("the refused cancel moved the order to %s", got)
	}

	r = cancel(ordersports.CancelOrderRequest{Reason: "customer withdrew"})
	var answered ordersports.OrderDto
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &answered) != nil {
		t.Fatalf("a cancel with nothing on the order and no choice: %d %s; want 200", r.Status, r.Body)
	}
	if answered.State != "cancelled" || answered.Cancellation == nil || answered.Cancellation.Money != "none" {
		t.Fatalf("the cancel's answer: %s %+v", answered.State, answered.Cancellation)
	}
	var settled *ordersports.CancellationDto
	hosttest.WaitFor(t, "the cancel's settlement settles", func() bool {
		settled = o.Read(t).Cancellation
		return settled != nil && settled.Settlement == "settled"
	})
	if settled.KeptPaise != 0 || settled.RefundedPaise != 0 || settled.FailureReason != "" {
		t.Fatalf("settlement: %+v; want nothing kept or refunded", settled)
	}
}
