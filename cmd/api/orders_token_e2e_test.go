//go:build integration

// arch-test:no-timeout-needed — newE2EFixtureAt → startWiredPostgresForHTTP uses context.WithTimeout(90s) internally;
// per-request HTTP uses t.Context(), and every wait below is bounded by waitFor.
//
// arch-test:no-synctest — the proof runs the real outbox forwarder and routers against a real Postgres; virtual time
// cannot model that.

// Apply credit plan 2 T7: a token is a receipt earmarked to its order. The receipt is recorded pending; the order takes
// it as its token by event (token_paid) and the money side holds it; once the order is packed and invoiced, the
// invoice's money step applies the held amount to the invoice. No route records a receipt until Task 13, so the
// receipt is recorded through the command the route will call.

package main

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

func TestE2E_OrdersTokenReceiptAppliedOnInvoice(t *testing.T) {
	f := newE2EFixtureAt(t, time.Now)
	startOrderEventStack(t, f.Pool)
	owner := f.registerAndLogin(t, "token-receipt")
	lead := f.seedLeadAssignedTo(t, owner.TenantID, uuid.NewString())
	_, orderID := f.quoteAndOrder(t, owner.AccessToken, lead)
	orderPath := "/api/v1/orders/orders/" + orderID
	read := func() ordersports.OrderDto {
		var o ordersports.OrderDto
		r := f.authedJSON(t, http.MethodGet, orderPath, owner.AccessToken, nil)
		if r.status != http.StatusOK || json.Unmarshal(r.body, &o) != nil {
			t.Fatalf("read the order: %d %s", r.status, r.body)
		}
		return o
	}

	pool, tx := f.Pool, pg.NewTransactor(f.Pool)
	record := orderscommand.NewRecordReceiptHandler(tx, ordersadapters.NewCustomerAccountRepository(pool, tx), ordersadapters.NewOrderRepository(pool, tx),
		ordersadapters.NewReceiptRepository(pool, tx), ordersadapters.NewCreditApplicationRepository(pool, tx), ordersadapters.NewCreditBalances(pool, tx),
		ordersadapters.NewDocumentNumberAllocator(pool), ordersadapters.NewPolicyReplicaRepository(pool, tx), time.Now,
		func() receipt.ID { return receipt.ID(ids.NewV7().String()) }, func() creditapplication.ID { return creditapplication.ID(ids.NewV7().String()) })
	const token = 30_000
	res, err := record.Handle(tenancy.WithID(t.Context(), tenancy.ID(owner.TenantID)), orderscommand.RecordReceiptCommand{
		TenantID: tenant.ID(owner.TenantID), By: membership.ID(owner.MembershipID), Author: creditapplication.Author{MembershipID: membership.ID(owner.MembershipID)},
		CustomerLeadID: lead, AmountPaise: token, Method: "upi", Reference: "UTR-" + uuid.NewString()[:8], OrderID: orderID,
	})
	if err != nil {
		t.Fatalf("record the token receipt: %v", err)
	}

	waitFor(t, "the order takes the receipt as its token and the money side holds it", func() bool {
		o := read()
		return o.State == "token_paid" && o.Token != nil && o.Token.Earmark == "held"
	})
	if tk := read().Token; tk.Kind != "receipt" || tk.ReceiptID != res.ReceiptID.String() || tk.Number != res.Number || tk.AmountPaise != token || tk.Applying {
		t.Fatalf("the order's token: %+v", tk)
	}
	if r := f.authedJSON(t, http.MethodPost, orderPath+"/confirm", owner.AccessToken, nil); r.status != http.StatusOK {
		t.Fatalf("confirm: %d %s", r.status, r.body)
	}
	if r := f.authedJSON(t, http.MethodPost, orderPath+"/pack", owner.AccessToken,
		ordersports.PackOrderRequest{CarrierName: "BlueDart", BoxCount: 1, WeightGrams: 100}); r.status != http.StatusOK {
		t.Fatalf("pack: %d %s", r.status, r.body)
	}
	// the order event stack runs no auto-invoice: the invoice is issued on its route, as the auto-invoice would
	if r := f.authedJSON(t, http.MethodPost, orderPath+"/invoice", owner.AccessToken, nil); r.status != http.StatusOK {
		t.Fatalf("invoice: %d %s", r.status, r.body)
	}
	var o ordersports.OrderDto
	waitFor(t, "the invoice's money step applies the token to the invoice", func() bool {
		o = read()
		return o.Receivable != nil && o.Receivable.OutstandingPaise == o.GrandTotalPaise-token
	})
	if o.State != "invoiced" {
		t.Fatalf("the order after the invoice: %s", o.State)
	}
	if o.Token == nil || o.Token.Earmark != "applied" || o.Token.AppliedPaise != token || o.Token.Applying || o.Token.Stalled || len(o.StalledReceipts) != 0 {
		t.Fatalf("the order's token after the invoice: %+v", o.Token)
	}
}
