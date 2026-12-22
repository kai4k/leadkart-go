//go:build integration

// arch-test:no-timeout-needed — newE2EFixtureAt / newE2EChainFixture → startWiredPostgresForHTTP use
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context(), and every wait below is bounded by waitFor.
//
// arch-test:no-synctest — the token saga and the receipt cancel's order step run through the real outbox forwarder and
// routers against a real Postgres; virtual time cannot model that.
//
// arch-test:raw-sql-reason — no route lists a customer's opening receivables by bill number, so openingIDs reads
// them from orders.opening_receivables in the company's own transaction.

// Apply credit plan 2 Task 13, through the real server: receipts (money received, with or without bills, a token for an
// order), the application of a customer's credit to its bills and its reversal, a receipt's cancel with the person's
// choice for its order, the refund of money on account and its reversal, each write replayed once by its X-Command-Id,
// and the lead scope of every one of them; and Task 14's reads, the credit-application lists and a customer's credits.

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	inventorysubscribers "github.com/leadkart/leadkart-go/internal/inventory/ports/subscribers"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
	"github.com/leadkart/leadkart-go/internal/orders/orderstest"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

const receiptsPath = "/api/v1/orders/receipts"

// tokenSagaPools are the pools a running test stack carries the token saga on (startFulfilmentStackWith records them):
// payToken starts the order event stack only on a pool none runs on, never a second consumer of the same events.
var tokenSagaPools sync.Map

// readOrder is GET /orders/orders/{orderId} as the caller sees it.
func readOrder(t *testing.T, f e2eFixture, tok, orderID string) ordersports.OrderDto {
	t.Helper()
	r := f.authedJSON(t, http.MethodGet, "/api/v1/orders/orders/"+orderID, tok, nil)
	var dto ordersports.OrderDto
	if r.status != http.StatusOK || json.Unmarshal(r.body, &dto) != nil {
		t.Fatalf("read the order: %d %s", r.status, r.body)
	}
	return dto
}

// payToken records the token of the order (quotation_approved) on the receipts route, a receipt for the order dated the
// day the order was made, and waits until the order takes it (token_paid) and the money side holds it: money received
// by hand is a receipt since the hand token route retired. The token saga runs on the pool's stack: the order event stack is
// started when no stack on the pool carries it.
// It returns the receipt's id.
func payToken(t *testing.T, f e2eFixture, tok, orderID string, amount int64) string {
	t.Helper()
	if _, running := tokenSagaPools.Load(f.Pool); !running {
		startOrderEventStack(t, f.Pool)
	}
	o := readOrder(t, f, tok, orderID)
	r := f.authedJSON(t, http.MethodPost, receiptsPath, tok, ordersports.RecordReceiptRequest{CustomerLeadID: o.CustomerLeadID, AmountPaise: amount,
		Method: "upi", Reference: "UTR-" + uuid.NewString(), ReceivedOn: o.CreatedAt.UTC().Format(time.DateOnly), OrderID: orderID})
	var created ordersports.CreatedNumberResponse
	if r.status != http.StatusCreated || json.Unmarshal(r.body, &created) != nil {
		t.Fatalf("record the token receipt: %d %s", r.status, r.body)
	}
	waitFor(t, "the order takes the receipt as its token and the money side holds it", func() bool {
		dto := readOrder(t, f, tok, orderID)
		return dto.State == "token_paid" && dto.Token != nil && dto.Token.Earmark == "held"
	})
	return created.ID
}

// readReceipt is GET /orders/receipts/{receiptId}.
func readReceipt(t *testing.T, f e2eFixture, tok, id string) ordersports.ReceiptDto {
	t.Helper()
	r := f.authedJSON(t, http.MethodGet, receiptsPath+"/"+id, tok, nil)
	var dto ordersports.ReceiptDto
	if r.status != http.StatusOK || json.Unmarshal(r.body, &dto) != nil {
		t.Fatalf("read the receipt: %d %s", r.status, r.body)
	}
	return dto
}

// recordReceipt records a receipt and answers its id, requiring 201.
func recordReceipt(t *testing.T, f e2eFixture, tok string, req ordersports.RecordReceiptRequest) string {
	t.Helper()
	if req.ReceivedOn == "" {
		req.ReceivedOn = businessToday()
	}
	r := f.authedJSON(t, http.MethodPost, receiptsPath, tok, req)
	var created ordersports.CreatedNumberResponse
	if r.status != http.StatusCreated || json.Unmarshal(r.body, &created) != nil || created.ID == "" || created.Number == "" {
		t.Fatalf("record the receipt: %d %s", r.status, r.body)
	}
	return created.ID
}

// receivableOf is GET /orders/receivables/{invoiceId}.
func receivableOf(t *testing.T, f e2eFixture, tok, invoiceID string) ordersports.ReceivableDto {
	t.Helper()
	r := f.authedJSON(t, http.MethodGet, "/api/v1/orders/receivables/"+invoiceID, tok, nil)
	var dto ordersports.ReceivableDto
	if r.status != http.StatusOK || json.Unmarshal(r.body, &dto) != nil {
		t.Fatalf("read the receivable: %d %s", r.status, r.body)
	}
	return dto
}

// A receipt set against an invoice as it is entered (the rest on account), and one with no bill at all (all on
// account): the invoice owes less by what was applied and counts it as applied in; each receipt keeps what is left on
// account; the customer's receipts list newest first, the token's included.
func TestE2E_OrdersReceipt_WithAndWithoutBills(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "rctbills")
	tok := owner.AccessToken
	orderID := invoicedOrderID(t, f, tok, "RCT-BILLS")
	o := readOrder(t, f, tok, orderID)
	before := receivableOf(t, f, tok, o.InvoiceID)
	if before.OutstandingPaise < 2 {
		t.Fatalf("the invoice owes %d after its token, want more", before.OutstandingPaise)
	}
	applied := before.OutstandingPaise / 2

	withBill := recordReceipt(t, f, tok, ordersports.RecordReceiptRequest{CustomerLeadID: o.CustomerLeadID, AmountPaise: applied + 1_000, Method: "neft",
		Reference: "UTR-" + uuid.NewString(), Applications: []ordersports.ApplicationLineDto{{TargetKind: "invoice", TargetID: o.InvoiceID, AmountPaise: applied}}})
	if got := readReceipt(t, f, tok, withBill); got.OnAccountPaise != 1_000 || got.Earmark != "none" || got.AmountPaise != applied+1_000 {
		t.Fatalf("the receipt with a bill: %+v, want 1,000 on account", got.ReceiptRowDto)
	}
	after := receivableOf(t, f, tok, o.InvoiceID)
	if after.OutstandingPaise != before.OutstandingPaise-applied || after.AppliedInPaise != before.AppliedInPaise+applied {
		t.Fatalf("the invoice after the receipt: outstanding %d applied in %d, want %d and %d", after.OutstandingPaise, after.AppliedInPaise,
			before.OutstandingPaise-applied, before.AppliedInPaise+applied)
	}

	noBill := recordReceipt(t, f, tok, ordersports.RecordReceiptRequest{CustomerLeadID: o.CustomerLeadID, AmountPaise: 7_000, Method: "cash"})
	if got := readReceipt(t, f, tok, noBill); got.OnAccountPaise != 7_000 || got.RefundedPaise != 0 {
		t.Fatalf("the receipt with no bill: %+v, want all on account", got.ReceiptRowDto)
	}
	if got := receivableOf(t, f, tok, o.InvoiceID); got.OutstandingPaise != after.OutstandingPaise {
		t.Fatalf("a receipt on account moved the invoice: %d, want %d", got.OutstandingPaise, after.OutstandingPaise)
	}

	r := f.authedJSON(t, http.MethodGet, receiptsPath+"?customer_lead_id="+o.CustomerLeadID+"&page_size=10", tok, nil)
	var list ordersports.ListReceiptsResponse
	if r.status != http.StatusOK || json.Unmarshal(r.body, &list) != nil {
		t.Fatalf("list the receipts: %d %s", r.status, r.body)
	}
	if len(list.Items) != 3 || list.Items[0].ID != noBill || list.Items[1].ID != withBill || list.Items[2].OrderID != orderID {
		t.Fatalf("the customer's receipts: %+v, want the two newest first, then the token", list.Items)
	}
	r = f.authedJSON(t, http.MethodGet, receiptsPath+"?order_id="+orderID, tok, nil)
	if r.status != http.StatusOK || json.Unmarshal(r.body, &list) != nil || len(list.Items) != 1 || list.Items[0].Earmark != "applied" {
		t.Fatalf("the order's receipts: %d %s, want its token, applied", r.status, r.body)
	}
}

// creditApplicationIDs are the applications and reversals naming target, oldest first, as the caller lists them
// (GET /orders/credit-applications?target_id=, newest first; one page holds them).
func creditApplicationIDs(t *testing.T, f e2eFixture, tok, target string) []string {
	t.Helper()
	page := listCreditApplications(t, f, tok, "target_id="+target)
	ids := make([]string, 0, len(page.Items))
	for i := len(page.Items) - 1; i >= 0; i-- {
		ids = append(ids, page.Items[i].ID)
	}
	return ids
}

// listCreditApplications is one page of GET /orders/credit-applications?<filter>, requiring 200.
func listCreditApplications(t *testing.T, f e2eFixture, tok, filter string) ordersports.ListCreditApplicationsResponse {
	t.Helper()
	r := f.authedJSON(t, http.MethodGet, "/api/v1/orders/credit-applications?page_size=100&"+filter, tok, nil)
	var page ordersports.ListCreditApplicationsResponse
	if r.status != http.StatusOK || json.Unmarshal(r.body, &page) != nil {
		t.Fatalf("list the credit applications (%s): %d %s", filter, r.status, r.body)
	}
	return page
}

// openingIDs are the customer's opening receivables by bill number ("" for the difference), in the company's own
// transaction.
func openingIDs(t *testing.T, f e2eFixture, tenantID string) map[string]string {
	t.Helper()
	out := map[string]string{}
	if err := pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT number, id::text FROM orders.opening_receivables WHERE tenant_id = $1`, tenantID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var number, id string
			if err := rows.Scan(&number, &id); err != nil {
				return err
			}
			out[number] = id
		}
		return rows.Err()
	}); err != nil {
		t.Fatalf("read the openings: %v", err)
	}
	return out
}

// An opening credit of 2,500 is set against the customer's two opening bills oldest first (1,000 clears the older, 1,500
// of the newer's 2,000): the answer is the credit as its GET, all applied out; the older bill owes nothing, the newer
// 500. Undoing the newer's application gives the credit 1,500 back and the newer owes 2,000 again; the answer is the
// credit again.
func TestE2E_OrdersOpeningCreditAppliedOldestFirstThenUndone(t *testing.T) {
	t.Parallel()
	w := newOpeningReceivablesWorld(t, "opcredit")
	tok := w.owner.AccessToken
	w.commit(t, uuid.New(),
		orderscommand.ImportOpeningReceivableRow{Key: "C1|OLD-1", PartyKey: "C1", BillNumber: "OLD-1", BillDate: "2026-04-01", OpenAmount: "10"},
		orderscommand.ImportOpeningReceivableRow{Key: "C1|NEW-2", PartyKey: "C1", BillNumber: "NEW-2", BillDate: "2026-05-01", OpenAmount: "20"},
		orderscommand.ImportOpeningReceivableRow{Key: "C1#difference", PartyKey: "C1", Entry: "Opening difference", BillDate: "2026-06-01", OpenAmount: "-25"})
	ids := openingIDs(t, w.f, w.owner.TenantID)
	older, newer, credit := ids["OLD-1"], ids["NEW-2"], ids[""]
	if older == "" || newer == "" || credit == "" {
		t.Fatalf("the openings: %v", ids)
	}

	r := w.f.authedJSON(t, http.MethodPost, "/api/v1/orders/credit-applications", tok, ordersports.ApplyCreditRequest{PartyID: w.customerC1,
		SourceKind: "opening", SourceID: credit, Applications: []ordersports.ApplicationLineDto{
			{TargetKind: "opening", TargetID: older, AmountPaise: 1_000}, {TargetKind: "opening", TargetID: newer, AmountPaise: 1_500}}})
	var src ordersports.OpeningReceivableDto
	if r.status != http.StatusOK || json.Unmarshal(r.body, &src) != nil || src.ID != credit || src.AppliedOutPaise != 2_500 || src.OutstandingPaise != 0 {
		t.Fatalf("apply: %d %s, want the credit, 2,500 applied out, nothing left", r.status, r.body)
	}
	opening := func(id string) ordersports.OpeningReceivableDto {
		t.Helper()
		x := w.f.authedJSON(t, http.MethodGet, "/api/v1/orders/opening-receivables/"+id, tok, nil)
		var dto ordersports.OpeningReceivableDto
		if x.status != http.StatusOK || json.Unmarshal(x.body, &dto) != nil {
			t.Fatalf("read opening %s: %d %s", id, x.status, x.body)
		}
		return dto
	}
	if o, n := opening(older), opening(newer); o.OutstandingPaise != 0 || o.AppliedInPaise != 1_000 || n.OutstandingPaise != 500 {
		t.Fatalf("after the apply: older %+v, newer %+v", o, n)
	}

	apps := creditApplicationIDs(t, w.f, tok, newer)
	if len(apps) != 1 {
		t.Fatalf("the newer bill's applications: %v", apps)
	}
	r = w.f.authedJSON(t, http.MethodPost, "/api/v1/orders/credit-applications/"+apps[0]+"/reversals", tok, ordersports.ReasonRequest{Reason: "wrong bill"})
	if r.status != http.StatusOK || json.Unmarshal(r.body, &src) != nil || src.ID != credit || src.AppliedOutPaise != 1_000 || src.OutstandingPaise != -1_500 {
		t.Fatalf("reverse: %d %s, want the credit holding 1,500 again", r.status, r.body)
	}
	if n := opening(newer); n.OutstandingPaise != 2_000 || n.AppliedInPaise != 0 {
		t.Fatalf("the newer bill after the reversal: %+v, want 2,000 owed again", n)
	}
	r = w.f.authedJSON(t, http.MethodPost, "/api/v1/orders/credit-applications/"+apps[0]+"/reversals", tok, ordersports.ReasonRequest{Reason: "again"})
	if r.status != http.StatusConflict || errorCode(t, r.body) != "already_reversed" {
		t.Fatalf("a second reversal: %d %s, want 409 already_reversed", r.status, r.body)
	}
}

// A token receipt of a token_paid order is cancelled with the person's choice for its order: keep is not offered there
// (409 order_choice_not_allowed, nothing written); back_to_quotation answers the cancelled receipt with its order step
// pending, the order goes back to quotation_approved by event, and the step then reads applied. The event path is
// paused across the cancel, so its answer is the pending step and never a race with the order's.
func TestE2E_OrdersReceiptCancellationWithOrderChoice(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	tok := f.registerAndLogin(t, "rctcancel").AccessToken
	events := startOrderEventStack(t, f.Pool)
	orderPath := ordersApprovedOrder(t, f, tok)
	orderID := orderPath[len("/api/v1/orders/orders/"):]
	token := payToken(t, f, tok, orderID, 25_000)
	cancel := receiptsPath + "/" + token + "/cancellations"
	if got := readReceipt(t, f, tok, token).Cancel; len(got.OrderChoices) != 2 || got.OrderChoices[0] != "back_to_quotation" ||
		got.OrderChoices[1] != "cancel_order" || got.Refusal != "" || got.Money == nil || len(got.Money.Choices) != 0 {
		t.Fatalf("the cancel offered on a token_paid order's token: %+v, want back_to_quotation and cancel_order, nothing else held", got)
	}

	r := f.authedJSON(t, http.MethodPost, cancel, tok, ordersports.CancelReceiptRequest{Reason: "entered twice", Order: "keep"})
	if r.status != http.StatusConflict || errorCode(t, r.body) != "order_choice_not_allowed" {
		t.Fatalf("keep on a token_paid order: %d %s, want 409 order_choice_not_allowed", r.status, r.body)
	}
	if got := readReceipt(t, f, tok, token); got.CancelledAt != nil {
		t.Fatalf("the refused cancel cancelled the receipt: %+v", got.ReceiptRowDto)
	}

	events.pause() // the receipt_cancelled event stays in the outbox until the answer is read
	r = f.authedJSON(t, http.MethodPost, cancel, tok, ordersports.CancelReceiptRequest{Reason: "entered twice", Order: "back_to_quotation"})
	var dto ordersports.ReceiptDto
	if r.status != http.StatusOK || json.Unmarshal(r.body, &dto) != nil || dto.CancelledAt == nil || dto.CancelReason != "entered twice" {
		t.Fatalf("cancel: %d %s", r.status, r.body)
	}
	if dto.OrderEffect == nil || dto.OrderEffect.Status != "pending" {
		t.Fatalf("the cancel's order step: %+v, want pending", dto.OrderEffect)
	}
	if got := readOrder(t, f, tok, orderID).State; got != "token_paid" {
		t.Fatalf("the order before the event: %s, want token_paid", got)
	}
	events.resume()
	waitFor(t, "the order goes back to quotation", func() bool { return readOrder(t, f, tok, orderID).State == "quotation_approved" })
	waitFor(t, "the order step reads applied", func() bool {
		e := readReceipt(t, f, tok, token).OrderEffect
		return e != nil && e.Status == "applied" && e.OrderState == "quotation_approved"
	})
	if got := readReceipt(t, f, tok, token).Cancel; got.Refusal != "already_cancelled" || len(got.OrderChoices) != 0 {
		t.Fatalf("the cancel offered after the cancel: %+v, want refusal already_cancelled", got)
	}
}

// An advance refund pays back money on a receipt's account (RFD-0001); undone, the money is on account again and the
// refund names its reversal; a second reversal is 409 already_reversed, a reversal of the reversal 409
// reversal_not_reversible.
func TestE2E_OrdersAdvanceRefund(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "rctrefund")
	tok := owner.AccessToken
	lead := f.seedLeadAssignedTo(t, owner.TenantID, uuid.NewString())
	id := recordReceipt(t, f, tok, ordersports.RecordReceiptRequest{CustomerLeadID: lead, AmountPaise: 10_000, Method: "neft"})

	r := f.authedJSON(t, http.MethodPost, receiptsPath+"/"+id+"/refunds", tok, ordersports.RefundAdvanceRequest{AmountPaise: 4_000, Method: "neft",
		RefundedOn: businessToday()})
	var refund ordersports.CreatedNumberResponse
	if r.status != http.StatusCreated || json.Unmarshal(r.body, &refund) != nil || refund.Number != "RFD-0001" {
		t.Fatalf("refund: %d %s, want 201 RFD-0001", r.status, r.body)
	}
	if got := readReceipt(t, f, tok, id); got.OnAccountPaise != 6_000 || got.RefundedPaise != 4_000 || len(got.Refunds) != 1 {
		t.Fatalf("after the refund: %+v", got)
	}

	reverse := "/api/v1/orders/advance-refunds/" + refund.ID + "/reversals"
	r = f.authedJSON(t, http.MethodPost, reverse, tok, ordersports.ReasonRequest{Reason: "paid twice"})
	var dto ordersports.ReceiptDto
	if r.status != http.StatusOK || json.Unmarshal(r.body, &dto) != nil || dto.ID != id || dto.OnAccountPaise != 10_000 || dto.RefundedPaise != 0 {
		t.Fatalf("reverse: %d %s, want the receipt with its money on account again", r.status, r.body)
	}
	if len(dto.Refunds) != 2 || dto.Refunds[0].ReversedByID == "" || dto.Refunds[1].ReversesID != refund.ID || dto.Refunds[1].Number != "" {
		t.Fatalf("the refunds after the reversal: %+v", dto.Refunds)
	}
	if r = f.authedJSON(t, http.MethodPost, reverse, tok, ordersports.ReasonRequest{Reason: "again"}); r.status != http.StatusConflict ||
		errorCode(t, r.body) != "already_reversed" {
		t.Fatalf("a second reversal: %d %s, want 409 already_reversed", r.status, r.body)
	}
	r = f.authedJSON(t, http.MethodPost, "/api/v1/orders/advance-refunds/"+dto.Refunds[1].ID+"/reversals", tok, ordersports.ReasonRequest{Reason: "x"})
	if r.status != http.StatusConflict || errorCode(t, r.body) != "reversal_not_reversible" {
		t.Fatalf("a reversal of the reversal: %d %s, want 409 reversal_not_reversible", r.status, r.body)
	}
}

// Every credit write, sent twice under one X-Command-Id, writes once and answers the second time with the first answer,
// marked as a replay: a receipt, an application, its reversal, a receipt's cancel, a refund and its reversal.
func TestE2E_OrdersCreditWrites_ReplayWritesOnce(t *testing.T) {
	t.Parallel()
	f, _ := newE2EChainFixture(t, nil)
	owner := f.registerAndLogin(t, "rctreplay")
	tok := owner.AccessToken
	lead := f.seedLeadAssignedTo(t, owner.TenantID, uuid.NewString())
	today := businessToday()
	send := func(path string, body any, commandID string) httpResp {
		t.Helper()
		return f.doWithHeaders(t, http.MethodPost, path, tok, body, map[string]string{"X-Forwarded-For": "198.51.100.78", "X-Command-Id": commandID})
	}
	once := func(stage, path string, body any, status int) httpResp {
		t.Helper()
		id := uuid.NewString()
		first := send(path, body, id)
		if first.status != status || first.header.Get("X-Idempotent-Replay") != "" {
			t.Fatalf("%s: first call %d replay=%q %s, want a fresh %d", stage, first.status, first.header.Get("X-Idempotent-Replay"), first.body, status)
		}
		again := send(path, body, id)
		if again.status != status || again.header.Get("X-Idempotent-Replay") != "true" || string(again.body) != string(first.body) {
			t.Fatalf("%s: the retry %d replay=%q %s, want the first answer replayed", stage, again.status, again.header.Get("X-Idempotent-Replay"), again.body)
		}
		return first
	}
	count := func() int {
		t.Helper()
		r := f.authedJSON(t, http.MethodGet, receiptsPath+"?customer_lead_id="+lead, tok, nil)
		var list ordersports.ListReceiptsResponse
		if r.status != http.StatusOK || json.Unmarshal(r.body, &list) != nil {
			t.Fatalf("list: %d %s", r.status, r.body)
		}
		return len(list.Items)
	}

	recorded := decodeInto[ordersports.CreatedNumberResponse](t, once("record a receipt", receiptsPath,
		ordersports.RecordReceiptRequest{CustomerLeadID: lead, AmountPaise: 10_000, Method: "upi", ReceivedOn: today}, http.StatusCreated).body)
	if n := count(); n != 1 {
		t.Fatalf("receipts after a replayed record: %d, want 1", n)
	}
	source := decodeInto[ordersports.CreatedNumberResponse](t, once("record a second receipt", receiptsPath,
		ordersports.RecordReceiptRequest{CustomerLeadID: lead, AmountPaise: 5_000, Method: "upi", ReceivedOn: today}, http.StatusCreated).body)

	refunded := decodeInto[ordersports.CreatedNumberResponse](t, once("refund", receiptsPath+"/"+recorded.ID+"/refunds",
		ordersports.RefundAdvanceRequest{AmountPaise: 1_000, Method: "neft", RefundedOn: today}, http.StatusCreated).body)
	if got := readReceipt(t, f, tok, recorded.ID); got.RefundedPaise != 1_000 || len(got.Refunds) != 1 {
		t.Fatalf("after a replayed refund: %+v, want one refund of 1,000", got.ReceiptRowDto)
	}
	once("reverse the refund", "/api/v1/orders/advance-refunds/"+refunded.ID+"/reversals", ordersports.ReasonRequest{Reason: "wrong"}, http.StatusOK)
	if got := readReceipt(t, f, tok, recorded.ID); got.RefundedPaise != 0 || len(got.Refunds) != 2 {
		t.Fatalf("after a replayed reversal: %+v, want the refund and one reversal", got.ReceiptRowDto)
	}

	// an opening bill for the second receipt to be applied to
	opening := postOpeningBill(t, f, owner, lead, 3_000)
	once("apply", "/api/v1/orders/credit-applications", ordersports.ApplyCreditRequest{PartyID: lead, SourceKind: "receipt", SourceID: source.ID,
		Applications: []ordersports.ApplicationLineDto{{TargetKind: "opening", TargetID: opening, AmountPaise: 2_000}}}, http.StatusOK)
	apps := creditApplicationIDs(t, f, owner.AccessToken, opening)
	if len(apps) != 1 {
		t.Fatalf("applications after a replayed apply: %v, want 1", apps)
	}
	once("reverse the application", "/api/v1/orders/credit-applications/"+apps[0]+"/reversals", ordersports.ReasonRequest{Reason: "wrong"}, http.StatusOK)
	if got := creditApplicationIDs(t, f, owner.AccessToken, opening); len(got) != 2 {
		t.Fatalf("rows after a replayed reversal: %v, want the application and one reversal", got)
	}
	once("cancel", receiptsPath+"/"+source.ID+"/cancellations", ordersports.CancelReceiptRequest{Reason: "entered twice"}, http.StatusOK)
	if got := readReceipt(t, f, tok, source.ID); got.CancelledAt == nil {
		t.Fatal("the replayed cancel did not cancel the receipt")
	}
}

// postOpeningBill posts one opening bill of the customer lead owing paise (an old-books bill dated 2026-04-10), as the
// importer posts it, and returns its id.
func postOpeningBill(t *testing.T, f e2eFixture, owner registeredTenant, lead string, owing int64) string {
	t.Helper()
	tid := tenant.ID(owner.TenantID)
	bill, err := openingreceivable.New(openingreceivable.NewInput{ID: openingreceivable.ID(uuid.NewString()), TenantID: tid, CustomerLeadID: lead,
		Kind: openingreceivable.KindBill, Number: "OB-" + uuid.NewString()[:8], BillDate: time.Date(2026, 4, 10, 0, 0, 0, 0, time.UTC), TermsDays: 30,
		OpenPaise: owing, ImportID: uuid.NewString(), Actor: membership.ID(owner.MembershipID), Now: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	if err := ordersadapters.NewOpeningReceivableRepository(f.Pool, pg.NewTransactor(f.Pool)).AddMany(t.Context(), tid,
		[]*openingreceivable.OpeningReceivable{bill}); err != nil {
		t.Fatalf("post the opening bill: %v", err)
	}
	return bill.ID().String()
}

// Final contract review I1: a customer that is not there is 404 lead_not_found on both credit writes for a caller who
// sees the whole company (the owner), and nothing is written.
func TestE2E_OrdersCreditWrites_UnknownCustomerForTheWholeCompany(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "rctghost")
	known := f.seedLeadAssignedTo(t, owner.TenantID, uuid.NewString())
	src := recordReceipt(t, f, owner.AccessToken, ordersports.RecordReceiptRequest{CustomerLeadID: known, AmountPaise: 1_000, Method: "upi"})
	opening := postOpeningBill(t, f, owner, known, 500)
	ghost := uuid.NewString()
	for _, c := range []struct {
		name, path string
		body       any
	}{
		{"record", receiptsPath, ordersports.RecordReceiptRequest{CustomerLeadID: ghost, AmountPaise: 1_000, Method: "upi", ReceivedOn: businessToday()}},
		{"apply", "/api/v1/orders/credit-applications", ordersports.ApplyCreditRequest{PartyID: ghost, SourceKind: "receipt", SourceID: src,
			AppliedOn: businessToday(), Applications: []ordersports.ApplicationLineDto{{TargetKind: "opening", TargetID: opening, AmountPaise: 100}}}},
		{"cheque", "/api/v1/orders/cheques", ordersports.RecordChequeRequest{CustomerLeadID: ghost, Number: "000321", DraweeBank: "HDFC Bank",
			DrawerName: "Ghost", AmountPaise: 1_000, ChequeDate: businessToday(), ReceivedOn: businessToday()}},
		{"cheque series", "/api/v1/orders/cheque-series", ordersports.RecordChequeSeriesRequest{CustomerLeadID: ghost, DraweeBank: "HDFC Bank",
			DrawerName: "Ghost", ReceivedOn: businessToday(), Cheques: []ordersports.ChequeSeriesItem{{Number: "000322", ChequeDate: businessToday(), AmountPaise: 1_000}}}},
	} {
		if r := f.authedJSON(t, http.MethodPost, c.path, owner.AccessToken, c.body); r.status != http.StatusNotFound || errorCode(t, r.body) != "lead_not_found" {
			t.Errorf("%s for a customer not there: %d %s, want 404 lead_not_found", c.name, r.status, r.body)
		}
	}
	r := f.authedJSON(t, http.MethodGet, receiptsPath, owner.AccessToken, nil)
	var list ordersports.ListReceiptsResponse
	if r.status != http.StatusOK || json.Unmarshal(r.body, &list) != nil || len(list.Items) != 1 || list.Items[0].ID != src {
		t.Fatalf("the owner's receipts: %d %s, want only the known customer's", r.status, r.body)
	}
	if got := readReceipt(t, f, owner.AccessToken, src); got.OnAccountPaise != 1_000 {
		t.Fatalf("the refused apply moved the receipt: %+v", got.ReceiptRowDto)
	}
}

// Outside the caller's lead scope (ADR 0075): the receipts list omits a receipt, its GET is 404, and every credit write
// is 404 before any 409 or 422 (each body below would be refused otherwise) and writes nothing.
func TestE2E_OrdersReceipts_LeadScope(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "rctscope")
	p := permission.IdentityPermissions.Orders
	rep := f.createMember(t, owner, "rep")
	f.assignRole(t, owner.AccessToken, rep.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	f.grantOverrides(t, owner.AccessToken, rep.membershipID, []string{p.Payments.Record, p.Payments.Read}, nil)
	repTok := f.loginToken(t, rep.email, rep.password)

	other := f.seedLeadAssignedTo(t, owner.TenantID, uuid.NewString())
	mine := f.seedLeadAssignedTo(t, owner.TenantID, rep.membershipID)
	theirs := recordReceipt(t, f, owner.AccessToken, ordersports.RecordReceiptRequest{CustomerLeadID: other, AmountPaise: 10_000, Method: "upi"})
	own := recordReceipt(t, f, repTok, ordersports.RecordReceiptRequest{CustomerLeadID: mine, AmountPaise: 1_000, Method: "upi"})
	r := f.authedJSON(t, http.MethodPost, receiptsPath+"/"+theirs+"/refunds", owner.AccessToken, ordersports.RefundAdvanceRequest{AmountPaise: 1_000,
		Method: "neft", RefundedOn: businessToday()})
	refund := decodeInto[ordersports.CreatedNumberResponse](t, r.body)
	opening := postOpeningBill(t, f, owner, other, 3_000)
	r = f.authedJSON(t, http.MethodPost, "/api/v1/orders/credit-applications", owner.AccessToken, ordersports.ApplyCreditRequest{PartyID: other,
		SourceKind: "receipt", SourceID: theirs, Applications: []ordersports.ApplicationLineDto{{TargetKind: "opening", TargetID: opening, AmountPaise: 1_000}}})
	if r.status != http.StatusOK {
		t.Fatalf("the owner applies: %d %s", r.status, r.body)
	}
	app := creditApplicationIDs(t, f, owner.AccessToken, opening)[0]

	r = f.authedJSON(t, http.MethodGet, receiptsPath, repTok, nil)
	var list ordersports.ListReceiptsResponse
	if r.status != http.StatusOK || json.Unmarshal(r.body, &list) != nil || len(list.Items) != 1 || list.Items[0].CustomerLeadID != mine {
		t.Fatalf("the rep's list: %d %s, want only their customer's receipt", r.status, r.body)
	}
	if r = f.authedJSON(t, http.MethodGet, receiptsPath+"/"+theirs, repTok, nil); r.status != http.StatusNotFound || errorCode(t, r.body) != "receipt_not_found" {
		t.Fatalf("GET another's receipt: %d %s, want 404 receipt_not_found", r.status, r.body)
	}
	today := businessToday()
	lines := func(target string, amount int64) []ordersports.ApplicationLineDto {
		return []ordersports.ApplicationLineDto{{TargetKind: "opening", TargetID: target, AmountPaise: amount}}
	}
	for _, c := range []struct {
		name, path string
		body       any
		status     int
		code       string
		field      string // the errors key the answer names, "" for none
	}{
		// each would be refused (409/422) in scope: too much, a method by hand, a reversal twice
		{"record", receiptsPath, ordersports.RecordReceiptRequest{CustomerLeadID: other, AmountPaise: 1_000, Method: "order_transfer", ReceivedOn: today},
			404, "lead_not_found", ""},
		{"apply", "/api/v1/orders/credit-applications", ordersports.ApplyCreditRequest{PartyID: other, SourceKind: "receipt", SourceID: theirs,
			Applications: lines(opening, 999_999)}, 404, "lead_not_found", ""},
		{"reverse", "/api/v1/orders/credit-applications/" + app + "/reversals", ordersports.ReasonRequest{Reason: ""}, 404, "credit_application_not_found", ""},
		{"cancel", receiptsPath + "/" + theirs + "/cancellations", ordersports.CancelReceiptRequest{Reason: "x", Order: "keep"}, 404, "receipt_not_found", ""},
		{"refund", receiptsPath + "/" + theirs + "/refunds", ordersports.RefundAdvanceRequest{AmountPaise: 999_999, Method: "neft", RefundedOn: today},
			404, "receipt_not_found", ""},
		{"refund reversal", "/api/v1/orders/advance-refunds/" + refund.ID + "/reversals", ordersports.ReasonRequest{Reason: ""}, 404,
			"advance_refund_not_found", ""},
		// review M4: the probe answers first whenever the ids it needs parse, whatever else the body gets wrong (a date
		// missing or malformed, a field the command refuses)
		{"record without its date", receiptsPath, ordersports.RecordReceiptRequest{CustomerLeadID: other, AmountPaise: 1_000, Method: "upi"},
			404, "lead_not_found", ""},
		{"record with a malformed date", receiptsPath, ordersports.RecordReceiptRequest{CustomerLeadID: other, AmountPaise: 1_000, Method: "upi",
			ReceivedOn: "01/12/2026"}, 404, "lead_not_found", ""},
		{"refund without its date", receiptsPath + "/" + theirs + "/refunds", ordersports.RefundAdvanceRequest{AmountPaise: 1, Method: "neft"},
			404, "receipt_not_found", ""},
		{"cancel with a malformed refund date", receiptsPath + "/" + theirs + "/cancellations", ordersports.CancelReceiptRequest{Reason: "x",
			Order: "cancel_order", Money: "refund", Refund: &ordersports.RefundInstruction{Method: "neft", RefundedOn: "tomorrow"}}, 404, "receipt_not_found", ""},
		{"apply with a malformed date", "/api/v1/orders/credit-applications", ordersports.ApplyCreditRequest{PartyID: other, SourceKind: "receipt",
			SourceID: theirs, AppliedOn: "yesterday", Applications: lines(opening, 1)}, 404, "lead_not_found", ""},
		// only a body that cannot name what the probe reads answers its 422 first
		{"record naming no customer", receiptsPath, ordersports.RecordReceiptRequest{CustomerLeadID: "not-a-lead", AmountPaise: 1_000, Method: "upi",
			ReceivedOn: today}, 422, "validation_failed", "customer_lead_id"},
		{"record naming no order", receiptsPath, ordersports.RecordReceiptRequest{CustomerLeadID: other, AmountPaise: 1_000, Method: "upi",
			ReceivedOn: today, OrderID: "not-an-order"}, 422, "validation_failed", "order_id"},
		{"apply naming no source", "/api/v1/orders/credit-applications", ordersports.ApplyCreditRequest{PartyID: other, SourceKind: "receipt",
			SourceID: "not-a-receipt", Applications: lines(opening, 1)}, 422, "validation_failed", "source_id"},
		{"apply naming no target", "/api/v1/orders/credit-applications", ordersports.ApplyCreditRequest{PartyID: other, SourceKind: "receipt",
			SourceID: theirs, Applications: lines("not-a-bill", 1)}, 422, "validation_failed", "applications[0].target_id"},
		// review M5: within the rep's own customer, a source or a target of a customer the rep cannot see is as one that
		// does not exist (never not_same_party, which would confirm it does)
		{"apply from another's receipt", "/api/v1/orders/credit-applications", ordersports.ApplyCreditRequest{PartyID: mine, SourceKind: "receipt",
			SourceID: theirs, Applications: lines(opening, 1)}, 404, "credit_source_not_found", ""},
		{"apply to another's bill", "/api/v1/orders/credit-applications", ordersports.ApplyCreditRequest{PartyID: mine, SourceKind: "receipt",
			SourceID: own, Applications: lines(opening, 1)}, 404, "credit_target_not_found", "applications[0].target_id"},
		{"record against another's bill", receiptsPath, ordersports.RecordReceiptRequest{CustomerLeadID: mine, AmountPaise: 1_000, Method: "upi",
			ReceivedOn: today, Applications: lines(opening, 1)}, 404, "credit_target_not_found", "applications[0].target_id"},
	} {
		r := f.authedJSON(t, http.MethodPost, c.path, repTok, c.body)
		var got struct {
			Error  string              `json:"error"`
			Errors map[string][]string `json:"errors"`
		}
		if r.status != c.status || json.Unmarshal(r.body, &got) != nil || got.Error != c.code {
			t.Errorf("%s outside the scope: %d %s, want %d %s", c.name, r.status, r.body, c.status, c.code)
			continue
		}
		if _, named := got.Errors[c.field]; c.field != "" && !named {
			t.Errorf("%s outside the scope: %s, want errors[%q]", c.name, r.body, c.field)
		}
	}
	// a customer the caller sees is another customer's: not_same_party stays (the owner sees both)
	r = f.authedJSON(t, http.MethodPost, "/api/v1/orders/credit-applications", owner.AccessToken, ordersports.ApplyCreditRequest{PartyID: mine,
		SourceKind: "receipt", SourceID: theirs, Applications: lines(opening, 1)})
	if r.status != http.StatusUnprocessableEntity || errorCode(t, r.body) != "not_same_party" {
		t.Errorf("the owner applies another customer's receipt: %d %s, want 422 not_same_party", r.status, r.body)
	}
	if got := readReceipt(t, f, owner.AccessToken, own); got.OnAccountPaise != 1_000 {
		t.Fatalf("the refused writes moved the rep's receipt: %+v", got.ReceiptRowDto)
	}
	if got := readReceipt(t, f, owner.AccessToken, theirs); got.CancelledAt != nil || got.RefundedPaise != 1_000 || got.OnAccountPaise != 8_000 {
		t.Fatalf("the out-of-scope writes changed the receipt: %+v", got.ReceiptRowDto)
	}

	// Task 14: the credit reads probe the filter's customer first; another customer's is as one that does not exist
	for _, c := range []struct{ path, code string }{
		{"/api/v1/orders/credit-applications?party_id=" + other, "lead_not_found"},
		{"/api/v1/orders/credit-applications?source_id=" + theirs, "credit_source_not_found"},
		{"/api/v1/orders/credit-applications?target_id=" + opening, "credit_target_not_found"},
		{"/api/v1/orders/customers/" + other + "/credits", "lead_not_found"},
	} {
		if r := f.authedJSON(t, http.MethodGet, c.path, repTok, nil); r.status != http.StatusNotFound || errorCode(t, r.body) != c.code {
			t.Errorf("GET %s outside the scope: %d %s, want 404 %s", c.path, r.status, r.body, c.code)
		}
	}
	if page := listCreditApplications(t, f, owner.AccessToken, "source_id="+theirs); len(page.Items) != 1 || page.Items[0].ID != app {
		t.Errorf("the owner lists the receipt's applications: %+v, want the one applied", page.Items)
	}
	if page := listCreditApplications(t, f, repTok, "party_id="+mine); len(page.Items) != 0 || page.HasMore {
		t.Errorf("the rep lists their customer's applications: %+v, want none", page)
	}
	r = f.authedJSON(t, http.MethodGet, "/api/v1/orders/customers/"+mine+"/credits", repTok, nil)
	var credits ordersports.CustomerCreditsDto
	if r.status != http.StatusOK || json.Unmarshal(r.body, &credits) != nil || credits.CreditToApplyPaise != 1_000 || len(credits.Credits) != 1 ||
		credits.Credits[0].SourceID != own {
		t.Errorf("the rep reads their customer's credits: %d %s, want the receipt's 1,000", r.status, r.body)
	}
}

// Task 14, through the real server: a customer's receipts on account and an application of one to an opening bill. The
// three lists (the customer's, the receipt's, the bill's) answer the application with both numbers; exactly one filter,
// each a UUID. The customer's credits list each receipt's money on account, oldest first, and their sum is the
// customer account's credit to apply.
func TestE2E_OrdersCreditReads(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "creditreads")
	tok := owner.AccessToken
	lead := f.seedLeadAssignedTo(t, owner.TenantID, uuid.NewString())
	today, err := time.Parse(time.DateOnly, businessToday())
	if err != nil {
		t.Fatal(err)
	}
	yesterday := today.AddDate(0, 0, -1).Format(time.DateOnly)
	older := recordReceipt(t, f, tok, ordersports.RecordReceiptRequest{CustomerLeadID: lead, AmountPaise: 10_000, Method: "neft", ReceivedOn: yesterday})
	newer := recordReceipt(t, f, tok, ordersports.RecordReceiptRequest{CustomerLeadID: lead, AmountPaise: 5_000, Method: "upi"})
	opening := postOpeningBill(t, f, owner, lead, 3_000)
	r := f.authedJSON(t, http.MethodPost, "/api/v1/orders/credit-applications", tok, ordersports.ApplyCreditRequest{PartyID: lead, SourceKind: "receipt",
		SourceID: older, Applications: []ordersports.ApplicationLineDto{{TargetKind: "opening", TargetID: opening, AmountPaise: 2_000}}})
	if r.status != http.StatusOK {
		t.Fatalf("apply: %d %s", r.status, r.body)
	}
	r = f.authedJSON(t, http.MethodGet, "/api/v1/orders/opening-receivables/"+opening, tok, nil)
	bill := decodeInto[ordersports.OpeningReceivableDto](t, r.body)
	olderNumber := readReceipt(t, f, tok, older).Number

	for _, filter := range []string{"party_id=" + lead, "source_id=" + older, "target_id=" + opening} {
		page := listCreditApplications(t, f, tok, filter)
		if len(page.Items) != 1 || page.HasMore {
			t.Fatalf("%s: %+v, want the one application", filter, page)
		}
		got := page.Items[0]
		if got.PartyID != lead || got.SourceKind != "receipt" || got.SourceID != older || got.SourceNumber != olderNumber || got.TargetKind != "opening" ||
			got.TargetID != opening || got.TargetNumber != bill.Number || got.AmountPaise != 2_000 || got.ReversesID != "" ||
			got.CreatedByMembershipID != owner.MembershipID || got.CreatedBySupport {
			t.Errorf("%s: %+v, want the application with %s and %s", filter, got, olderNumber, bill.Number)
		}
	}
	for _, c := range []struct {
		query  string
		status int
		code   string
	}{
		{"", http.StatusBadRequest, "invalid_filter"},
		{"?party_id=" + lead + "&target_id=" + opening, http.StatusBadRequest, "invalid_filter"},
		{"?party_id=not-a-lead", http.StatusBadRequest, "invalid_id"},
	} {
		if r := f.authedJSON(t, http.MethodGet, "/api/v1/orders/credit-applications"+c.query, tok, nil); r.status != c.status || errorCode(t, r.body) != c.code {
			t.Errorf("list %q: %d %s, want %d %s", c.query, r.status, r.body, c.status, c.code)
		}
	}

	r = f.authedJSON(t, http.MethodGet, "/api/v1/orders/customers/"+lead+"/credits", tok, nil)
	credits := decodeInto[ordersports.CustomerCreditsDto](t, r.body)
	want := []ordersports.CustomerCreditDto{
		{SourceKind: "receipt", SourceID: older, Number: olderNumber, Date: yesterday, AvailablePaise: 8_000},
		{SourceKind: "receipt", SourceID: newer, Number: readReceipt(t, f, tok, newer).Number, Date: businessToday(), AvailablePaise: 5_000},
	}
	if r.status != http.StatusOK || credits.CreditToApplyPaise != 13_000 || len(credits.Credits) != 2 || credits.Credits[0] != want[0] ||
		credits.Credits[1] != want[1] {
		t.Fatalf("the customer's credits: %d %s, want %+v summing 13,000", r.status, r.body, want)
	}
	r = f.authedJSON(t, http.MethodGet, "/api/v1/orders/customer-accounts/"+lead, tok, nil)
	if account := decodeInto[ordersports.CustomerAccountDto](t, r.body); r.status != http.StatusOK || account.CreditToApplyPaise != credits.CreditToApplyPaise {
		t.Errorf("the customer account: %d %s, want credit_to_apply_paise %d", r.status, r.body, credits.CreditToApplyPaise)
	}
	if r := f.authedJSON(t, http.MethodGet, "/api/v1/orders/customers/not-a-lead/credits", tok, nil); r.status != http.StatusBadRequest ||
		errorCode(t, r.body) != "invalid_id" {
		t.Errorf("credits of no UUID: %d %s, want 400 invalid_id", r.status, r.body)
	}
}

// clearedChequeOn records a cheque of the customer lead for paise allocated to the order (dated yesterday), deposits and
// clears it on its routes: its clearance writes the order's full payment, the only money received a payment is since the
// hand full payment retired (plan 2 Task 13).
func clearedChequeOn(t *testing.T, f e2eFixture, tok, lead, orderID string, paise int64) {
	t.Helper()
	day := time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	r := f.authedJSON(t, http.MethodPost, "/api/v1/orders/cheques", tok, ordersports.RecordChequeRequest{
		CustomerLeadID: lead, Number: fmt.Sprintf("%06d", uuid.New().ID()%1_000_000), DraweeBank: "HDFC Bank", DrawerName: "Sharma Medicos",
		AmountPaise: paise, ChequeDate: day, ReceivedOn: day, Allocations: []ordersports.ChequeAllocationDto{{OrderID: orderID, AmountPaise: paise}},
	})
	var chq ordersports.ChequeDto
	if r.status != http.StatusCreated || json.Unmarshal(r.body, &chq) != nil {
		t.Fatalf("record the cheque: %d %s", r.status, r.body)
	}
	base := "/api/v1/orders/cheques/" + chq.ID
	for _, step := range []string{"/deposits", "/clearances"} {
		if d := f.authedJSON(t, http.MethodPost, base+step, tok, nil); d.status != http.StatusOK {
			t.Fatalf("cheque %s: %d %s", step, d.status, d.body)
		}
	}
}

// businessToday is the company's business day now (the default policy's UTC+05:30), YYYY-MM-DD: a receipt, an
// application or a refund is never dated after it, and a bill issued now is dated it.
func businessToday() string { return expiry.BusinessDay(time.Now(), 330).Format(time.DateOnly) }

// A token_paid order reads the money it holds and the choices its cancel accepts (AC3b item 1): the token receipt, its
// amount, keep_as_advance and refund; a cancel that names a choice from the list is accepted, and once cancelled the
// order holds nothing a cancel decides, so the read has no held money.
func TestE2E_OrdersReadsHeldMoneyAndItsCancelChoices(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	tok := f.registerAndLogin(t, "heldmoney").AccessToken
	orderPath := ordersApprovedOrder(t, f, tok)
	orderID := orderPath[len("/api/v1/orders/orders/"):]
	if got := readOrder(t, f, tok, orderID); got.HeldMoney != nil {
		t.Fatalf("an order that holds nothing: held_money %+v, want absent", got.HeldMoney)
	}
	token := payToken(t, f, tok, orderID, 25_000)
	held := readOrder(t, f, tok, orderID).HeldMoney
	if held == nil || held.AmountPaise != 25_000 || len(held.Receipts) != 1 || held.Receipts[0].ID != token ||
		held.Receipts[0].AmountPaise != 25_000 || held.Receipts[0].Number == "" || held.BlockedBy != "" ||
		len(held.Choices) != 2 || held.Choices[0] != "keep_as_advance" || held.Choices[1] != "refund" {
		t.Fatalf("held money: %+v", held)
	}
	r := f.authedJSON(t, http.MethodPost, orderPath+"/cancel", tok, ordersports.CancelOrderRequest{Reason: "customer left", Money: held.Choices[0]})
	if r.status != http.StatusOK && r.status != http.StatusNoContent {
		t.Fatalf("cancel with a listed choice: %d %s", r.status, r.body)
	}
	if got := readOrder(t, f, tok, orderID); got.State != "cancelled" || got.HeldMoney != nil {
		t.Fatalf("after the cancel: state %s held_money %+v, want cancelled and absent", got.State, got.HeldMoney)
	}
}

// AC3b B: "Try again" of a step that did not finish. A token receipt the order has not answered (its events paused) is sent
// to the order again: 200 the receipt, still pending; once the order answered, nothing is pending (409 not_pending). A
// cancelled order whose settlement has not run is asked again from what the order kept; once settled, 409 not_pending, and
// an order that is not cancelled has nothing to retry. The notice of a receipt cancel's order step that did not fail has
// nothing to dismiss, and a reason outside 10 to 500 characters is refused before anything is written.
func TestE2E_OrdersTryAgainOfAStalledStep(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	tok := f.registerAndLogin(t, "tryagain").AccessToken
	events := startOrderEventStack(t, f.Pool)
	orderPath := ordersApprovedOrder(t, f, tok)
	orderID := orderPath[len("/api/v1/orders/orders/"):]
	o := readOrder(t, f, tok, orderID)

	if r := f.authedJSON(t, http.MethodPost, "/api/v1/orders/orders/"+orderID+"/cancellations/retry", tok, nil); r.status != http.StatusConflict || errorCode(t, r.body) != "not_pending" {
		t.Fatalf("retry the cancellation of an order that is not cancelled: %d %s, want 409 not_pending", r.status, r.body)
	}

	events.pause()
	token := recordReceipt(t, f, tok, ordersports.RecordReceiptRequest{CustomerLeadID: o.CustomerLeadID, AmountPaise: 25_000, Method: "upi",
		Reference: "UTR-" + uuid.NewString(), ReceivedOn: o.CreatedAt.UTC().Format(time.DateOnly), OrderID: orderID})
	retry := receiptsPath + "/" + token + "/retry"
	r := f.authedJSON(t, http.MethodPost, retry, tok, nil)
	var dto ordersports.ReceiptDto
	if r.status != http.StatusOK || json.Unmarshal(r.body, &dto) != nil || dto.Earmark != "pending" {
		t.Fatalf("retry the token the order has not answered: %d %s, want 200 pending", r.status, r.body)
	}
	events.resume()
	waitFor(t, "the order takes the token once", func() bool {
		d := readOrder(t, f, tok, orderID)
		return d.State == "token_paid" && d.Token != nil && d.Token.Earmark == "held"
	})
	if r := f.authedJSON(t, http.MethodPost, retry, tok, nil); r.status != http.StatusConflict || errorCode(t, r.body) != "not_pending" {
		t.Fatalf("retry a token the order answered: %d %s, want 409 not_pending", r.status, r.body)
	}
	if r := f.authedJSON(t, http.MethodPost, receiptsPath+"/"+uuid.NewString()+"/retry", tok, nil); r.status != http.StatusNotFound {
		t.Fatalf("retry a receipt that is not there: %d %s, want 404", r.status, r.body)
	}

	events.pause()
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/orders/orders/"+orderID+"/cancel", tok,
		ordersports.CancelOrderRequest{Reason: "customer withdrew", Money: "keep_as_advance"}); r.status != http.StatusOK {
		t.Fatalf("cancel the order: %d %s", r.status, r.body)
	}
	cancelRetry := "/api/v1/orders/orders/" + orderID + "/cancellations/retry"
	r = f.authedJSON(t, http.MethodPost, cancelRetry, tok, nil)
	var again ordersports.OrderDto
	if r.status != http.StatusOK || json.Unmarshal(r.body, &again) != nil || again.Cancellation == nil || again.Cancellation.Settlement != "pending" {
		t.Fatalf("retry the cancellation before it settled: %d %s, want 200 pending", r.status, r.body)
	}
	events.resume()
	waitFor(t, "the settlement runs once", func() bool {
		c := readOrder(t, f, tok, orderID).Cancellation
		return c != nil && c.Settlement == "settled" && c.KeptPaise == 25_000
	})
	if r := f.authedJSON(t, http.MethodPost, cancelRetry, tok, nil); r.status != http.StatusConflict || errorCode(t, r.body) != "not_pending" {
		t.Fatalf("retry a settled cancellation: %d %s, want 409 not_pending", r.status, r.body)
	}

	dismiss := receiptsPath + "/" + token + "/effect-dismissals"
	if r := f.authedJSON(t, http.MethodPost, dismiss, tok, ordersports.DismissOrderEffectRequest{Reason: "short"}); r.status != http.StatusUnprocessableEntity {
		t.Fatalf("dismiss with a short reason: %d %s, want 422", r.status, r.body)
	}
	if r := f.authedJSON(t, http.MethodPost, dismiss, tok, ordersports.DismissOrderEffectRequest{Reason: "The order was fixed by hand."}); r.status != http.StatusConflict || errorCode(t, r.body) != "not_pending" {
		t.Fatalf("dismiss a receipt with no failed step: %d %s, want 409 not_pending", r.status, r.body)
	}
}

// AC3b part 3: "Try again" of a receipt cancel the order has not answered. With the order's events paused the cancelled receipt
// reads its step pending; the retry sends the cancel's word again (200 the receipt, still pending), and when the events run the
// order takes the cancel once (the same step twice in the outbox applies once) and the retry then has nothing pending
// (409 not_pending). A receipt that was not cancelled and one that is not there have nothing to try again.
func TestE2E_OrdersTryAgainOfAReceiptCancel(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	tok := f.registerAndLogin(t, "rctcanretry").AccessToken
	events := startOrderEventStack(t, f.Pool)
	orderPath := ordersApprovedOrder(t, f, tok)
	orderID := orderPath[len("/api/v1/orders/orders/"):]
	token := payToken(t, f, tok, orderID, 25_000)
	retry := receiptsPath + "/" + token + "/cancellations/retry"

	if r := f.authedJSON(t, http.MethodPost, retry, tok, nil); r.status != http.StatusConflict || errorCode(t, r.body) != "not_pending" {
		t.Fatalf("retry the cancel of a receipt that was not cancelled: %d %s, want 409 not_pending", r.status, r.body)
	}
	if r := f.authedJSON(t, http.MethodPost, receiptsPath+"/"+uuid.NewString()+"/cancellations/retry", tok, nil); r.status != http.StatusNotFound {
		t.Fatalf("retry the cancel of a receipt that is not there: %d %s, want 404", r.status, r.body)
	}

	events.pause()
	if r := f.authedJSON(t, http.MethodPost, receiptsPath+"/"+token+"/cancellations", tok,
		ordersports.CancelReceiptRequest{Reason: "entered twice", Order: "back_to_quotation"}); r.status != http.StatusOK {
		t.Fatalf("cancel the receipt: %d %s", r.status, r.body)
	}
	r := f.authedJSON(t, http.MethodPost, retry, tok, nil)
	var dto ordersports.ReceiptDto
	if r.status != http.StatusOK || json.Unmarshal(r.body, &dto) != nil || dto.OrderEffect == nil || dto.OrderEffect.Status != "pending" {
		t.Fatalf("retry the cancel before the order answered: %d %s, want 200 with the step pending", r.status, r.body)
	}
	events.resume()
	waitFor(t, "the order goes back to quotation once", func() bool {
		e := readReceipt(t, f, tok, token).OrderEffect
		return readOrder(t, f, tok, orderID).State == "quotation_approved" && e != nil && e.Status == "applied"
	})
	if r := f.authedJSON(t, http.MethodPost, retry, tok, nil); r.status != http.StatusConflict || errorCode(t, r.body) != "not_pending" {
		t.Fatalf("retry the cancel the order answered: %d %s, want 409 not_pending", r.status, r.body)
	}
}

// AC3b part 3: dismissing a failed order step, through the real path. A token receipt is cancelled with "back to quotation"
// while the order's events are paused; the order is cancelled meanwhile, so when the events run the order refuses the step
// (order_moved_on): the receipt reads its step failed and the order lists it. Dismissed with a reason, the order stops listing
// it and the receipt's history still shows the failed step and who dismissed it and why. The same command id again is the
// first answer replayed and writes nothing; another id finds nothing left to dismiss (409 not_pending).
func TestE2E_OrdersDismissesAFailedOrderStep(t *testing.T) {
	t.Parallel()
	f, _ := newE2EChainFixture(t, nil) // the public chain: the command id is replayed there
	tok := f.registerAndLogin(t, "rctdismiss").AccessToken
	events := startOrderEventStack(t, f.Pool)
	orderPath := ordersApprovedOrder(t, f, tok)
	orderID := orderPath[len("/api/v1/orders/orders/"):]
	token := payToken(t, f, tok, orderID, 25_000)

	events.pause()
	if r := f.authedJSON(t, http.MethodPost, receiptsPath+"/"+token+"/cancellations", tok,
		ordersports.CancelReceiptRequest{Reason: "entered twice", Order: "back_to_quotation"}); r.status != http.StatusOK {
		t.Fatalf("cancel the receipt: %d %s", r.status, r.body)
	}
	if r := f.authedJSON(t, http.MethodPost, orderPath+"/cancel", tok, ordersports.CancelOrderRequest{Reason: "customer withdrew", Money: "keep_as_advance"}); r.status != http.StatusOK {
		t.Fatalf("cancel the order meanwhile: %d %s", r.status, r.body)
	}
	events.resume()
	waitFor(t, "the order refuses the step", func() bool {
		e := readReceipt(t, f, tok, token).OrderEffect
		return e != nil && e.Status == "failed"
	})
	if got := readReceipt(t, f, tok, token).OrderEffect; got.Reason != "order_moved_on" || got.Dismissal != nil {
		t.Fatalf("the failed step: %+v, want order_moved_on, not dismissed", got)
	}
	if got := readOrder(t, f, tok, orderID).ReceiptEffects; len(got) != 1 || got[0].ReceiptID != token {
		t.Fatalf("the order lists the failed step: %+v, want the one of %s", got, token)
	}

	dismiss := receiptsPath + "/" + token + "/effect-dismissals"
	commandID := uuid.NewString()
	send := func(id string) httpResp {
		return f.doWithHeaders(t, http.MethodPost, dismiss, tok, ordersports.DismissOrderEffectRequest{Reason: "The order was cancelled by hand."},
			map[string]string{"X-Command-Id": id})
	}
	first := send(commandID)
	var dto ordersports.ReceiptDto
	if first.status != http.StatusOK || json.Unmarshal(first.body, &dto) != nil || dto.OrderEffect == nil || dto.OrderEffect.Dismissal == nil {
		t.Fatalf("dismiss: %d %s, want 200 with the dismissal", first.status, first.body)
	}
	if d := dto.OrderEffect.Dismissal; d.Reason != "The order was cancelled by hand." || d.DismissedByMembership == "" || d.DismissedBySupport {
		t.Fatalf("the dismissal: %+v, want the reason and the member who dismissed it", d)
	}
	if got := readOrder(t, f, tok, orderID).ReceiptEffects; len(got) != 0 {
		t.Fatalf("the order after the dismissal still lists %+v", got)
	}
	if got := readReceipt(t, f, tok, token).OrderEffect; got == nil || got.Status != "failed" || got.Dismissal == nil || got.Dismissal.DismissedAt != dto.OrderEffect.Dismissal.DismissedAt {
		t.Fatalf("the receipt's history after the dismissal: %+v, want the failed step with its dismissal", got)
	}

	again := send(commandID)
	if again.status != http.StatusOK || again.header.Get("X-Idempotent-Replay") != "true" || string(again.body) != string(first.body) {
		t.Fatalf("the same command id again: %d replay=%q, want the first answer replayed", again.status, again.header.Get("X-Idempotent-Replay"))
	}
	var dismissed bool
	if err := pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), tenantOfToken(t, tok), func(ctx context.Context, tx pgx.Tx) (err error) {
		dismissed, err = orderstest.ReceiptEffectDismissed(ctx, tx, tenant.ID(tenantOfToken(t, tok)), token)
		return err
	}); err != nil || !dismissed {
		t.Fatalf("dismissal written for the receipt: %v (%v), want one", dismissed, err)
	}
	if r := send(uuid.NewString()); r.status != http.StatusConflict || errorCode(t, r.body) != "not_pending" {
		t.Fatalf("dismiss again under another command id: %d %s, want 409 not_pending", r.status, r.body)
	}
}

// AC3b part 3: the receipts list on the list framework (ADR 0089), over HTTP: the sort the caller asked for and answered,
// the status / method / date filters, a text search over the number and the reference, a cursor that keeps its sort, and
// the refusals (a sort the list does not have, a cursor of another sort, a status it has not, a text too short).
func TestE2E_OrdersReceiptsListSortFilterSearchAndCursor(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	tok := f.registerAndLogin(t, "rctlist").AccessToken
	lead := f.leadFor(t, tok)
	day := func(back int) string { return time.Now().AddDate(0, 0, -back).Format(time.DateOnly) }
	rec := func(amount int64, method, ref string, back int) string {
		return recordReceipt(t, f, tok, ordersports.RecordReceiptRequest{CustomerLeadID: lead, AmountPaise: amount, Method: method, Reference: ref, ReceivedOn: day(back)})
	}
	a := rec(30_000, "upi", "UTR-ALPHA", 3)
	b := rec(10_000, "cash", "", 2)
	c := rec(20_000, "upi", "UTR-BRAVO", 1)
	if r := f.authedJSON(t, http.MethodPost, receiptsPath+"/"+b+"/cancellations", tok, ordersports.CancelReceiptRequest{Reason: "keyed twice"}); r.status != http.StatusOK {
		t.Fatalf("cancel the cash receipt: %d %s", r.status, r.body)
	}
	list := func(query string) ordersports.ListReceiptsResponse {
		t.Helper()
		r := f.authedJSON(t, http.MethodGet, receiptsPath+query, tok, nil)
		var out ordersports.ListReceiptsResponse
		if r.status != http.StatusOK || json.Unmarshal(r.body, &out) != nil {
			t.Fatalf("list receipts %q: %d %s", query, r.status, r.body)
		}
		return out
	}
	ids := func(l ordersports.ListReceiptsResponse) []string {
		out := make([]string, 0, len(l.Items))
		for _, it := range l.Items {
			out = append(out, it.ID)
		}
		return out
	}
	for _, tc := range []struct {
		query string
		sort  string
		want  []string
	}{
		{"", "date:desc", []string{c, b, a}},
		{"?sort=date:asc", "date:asc", []string{a, b, c}},
		{"?sort=amount:desc", "amount:desc", []string{a, c, b}},
		{"?sort=amount:asc", "amount:asc", []string{b, c, a}},
		{"?status=cancelled", "date:desc", []string{b}},
		{"?method=upi&sort=date:asc", "date:asc", []string{a, c}},
		{"?received_from=" + day(2) + "&received_to=" + day(1), "date:desc", []string{c, b}},
		{"?q=utr-bra", "date:desc", []string{c}},
	} {
		got := list(tc.query)
		if got.Sort != tc.sort || !slices.Equal(ids(got), tc.want) {
			t.Errorf("list receipts %q: sort %q ids %v, want sort %q ids %v", tc.query, got.Sort, ids(got), tc.sort, tc.want)
		}
	}

	first := list("?sort=amount:desc&page_size=2")
	if !first.HasMore || first.NextCursor == "" || !slices.Equal(ids(first), []string{a, c}) {
		t.Fatalf("first page by amount: %+v, want a and c with a next page", first)
	}
	second := list("?sort=amount:desc&page_size=2&cursor=" + first.NextCursor)
	if second.HasMore || !slices.Equal(ids(second), []string{b}) {
		t.Fatalf("second page by amount: %+v, want b and no more", second)
	}
	for _, tc := range []struct{ query, code string }{
		{"?sort=number:asc", "invalid_sort"},
		{"?sort=date:desc&cursor=" + first.NextCursor, "invalid_cursor"},
		{"?status=paid", "invalid_filter"},
		{"?q=a", "search_query_too_short"},
	} {
		r := f.authedJSON(t, http.MethodGet, receiptsPath+tc.query, tok, nil)
		if r.status != http.StatusBadRequest || errorCode(t, r.body) != tc.code {
			t.Errorf("list receipts %q: %d %s, want 400 %s", tc.query, r.status, r.body, tc.code)
		}
	}
}

// AC3b part 3 item 5: an order refund may name the day it was paid (paid_on) over HTTP. The day is answered as the payment's
// received_at; one after the business day is 422 paid_on date_in_future; one before the money came in is 422 paid_on
// before_money; paid_on beside received_at, and a day that is no date, are refused.
func TestE2E_OrdersRefundNamesTheDayItWasPaid(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	startFulfilmentStack(t, f.Pool)
	tok := f.registerAndLogin(t, "refundday").AccessToken
	lead := f.leadFor(t, tok)
	_, orderID := f.quoteAndOrder(t, tok, lead)
	orderPath := "/api/v1/orders/orders/" + orderID
	clearedChequeOn(t, f, tok, lead, orderID, 25_000) // money paid on the order that a refund may pay back
	today, err := time.Parse(time.DateOnly, businessToday())
	if err != nil {
		t.Fatalf("business today: %v", err)
	}
	refund := func(req ordersports.RecordPaymentRequest) httpResp {
		req.Kind, req.Method, req.AmountPaise = "refund", "upi", 1_000
		return f.authedJSON(t, http.MethodPost, orderPath+"/payments", tok, req)
	}
	expect := func(what string, r httpResp, status int, code string) {
		t.Helper()
		if r.status != status || (code != "" && !strings.Contains(string(r.body), code)) {
			t.Errorf("%s: %d %s, want %d %s", what, r.status, r.body, status, code)
		}
	}
	expect("a day after the business day", refund(ordersports.RecordPaymentRequest{PaidOn: today.AddDate(0, 0, 1).Format(time.DateOnly)}), http.StatusUnprocessableEntity, "date_in_future")
	expect("a day before the money came in", refund(ordersports.RecordPaymentRequest{PaidOn: today.AddDate(0, 0, -3).Format(time.DateOnly)}), http.StatusUnprocessableEntity, "before_money")
	expect("a day that is no date", refund(ordersports.RecordPaymentRequest{PaidOn: "yesterday"}), http.StatusBadRequest, "invalid_date")
	expect("today", refund(ordersports.RecordPaymentRequest{PaidOn: today.Format(time.DateOnly)}), http.StatusCreated, "")

	r := f.authedJSON(t, http.MethodGet, orderPath+"/payments", tok, nil)
	var list ordersports.ListPaymentsResponse
	if r.status != http.StatusOK || json.Unmarshal(r.body, &list) != nil {
		t.Fatalf("list the order's payments: %d %s", r.status, r.body)
	}
	found := false
	for _, p := range list.Payments {
		if p.Kind == "refund" {
			found = true
			if !expiry.BusinessDay(p.ReceivedAt, 330).Equal(today) { // the day itself, or now when the business day is ahead of UTC
				t.Errorf("the refund's received_at %s, want the day it was paid %s", p.ReceivedAt, today)
			}
		}
	}
	if !found {
		t.Errorf("the refund is not on the order's payments: %s", r.body)
	}
}

// AC3b fix wave I1: "Try again" of a cancellation restarts the stall clock the order read shows. A cancel whose settlement has
// not run reads stalled once it waited past the saga's stall time; the retry asks again and the order then reads not stalled
// (so the person sees the retry did something), until it has waited that long again.
func TestE2E_OrdersTryAgainOfACancellationRestartsItsStallClock(t *testing.T) {
	t.Parallel()
	var skew atomic.Int64
	f := newE2EFixtureClocks(t, time.Now, func() time.Time { return time.Now().Add(time.Duration(skew.Load())) }, false, 0, 0, nil)
	tok := f.registerAndLogin(t, "cancelclock").AccessToken
	events := startOrderEventStack(t, f.Pool)
	orderPath := ordersApprovedOrder(t, f, tok)
	orderID := orderPath[len("/api/v1/orders/orders/"):]
	payToken(t, f, tok, orderID, 25_000)

	events.pause()
	if r := f.authedJSON(t, http.MethodPost, orderPath+"/cancel", tok, ordersports.CancelOrderRequest{Reason: "customer withdrew", Money: "keep_as_advance"}); r.status != http.StatusOK {
		t.Fatalf("cancel the order: %d %s", r.status, r.body)
	}
	if c := readOrder(t, f, tok, orderID).Cancellation; c == nil || c.Settlement != "pending" || c.Stalled {
		t.Fatalf("a fresh cancel: %+v, want pending, not stalled", c)
	}
	skew.Store(int64(messaging.SagaStallAfter + time.Minute))
	if c := readOrder(t, f, tok, orderID).Cancellation; c == nil || !c.Stalled {
		t.Fatalf("a cancel unanswered past the stall time: %+v, want stalled", c)
	}

	r := f.authedJSON(t, http.MethodPost, "/api/v1/orders/orders/"+orderID+"/cancellations/retry", tok, nil)
	var again ordersports.OrderDto
	if r.status != http.StatusOK || json.Unmarshal(r.body, &again) != nil || again.Cancellation == nil || again.Cancellation.Stalled {
		t.Fatalf("the retry's answer: %d %s, want 200 pending and not stalled", r.status, r.body)
	}
	if c := readOrder(t, f, tok, orderID).Cancellation; c == nil || c.Settlement != "pending" || c.Stalled {
		t.Fatalf("the order read after the retry: %+v, want pending, not stalled", c)
	}
	skew.Add(int64(messaging.SagaStallAfter + time.Minute))
	if c := readOrder(t, f, tok, orderID).Cancellation; c == nil || !c.Stalled {
		t.Fatalf("the retry unanswered past the stall time again: %+v, want stalled", c)
	}
	events.resume()
}

// AC3b fix wave I2 and wave 2 (F2): every state the reads call stalled has a way out. The states are the ones
// [ordersports.StalledStates] lists, each with a scenario below (the test fails when one has none, or one is no state):
// the order is left waiting, the clock moves past the stall time, each reads stalled, its Try again is the state's route
// and answers 200 (never not_pending), and the read then says it is waiting afresh. The stock release waits because this
// stack leaves out Inventory's answer ([inventorysubscribers.HandlerReleaseOnOrderReopened]).
func TestE2E_OrdersEveryStalledStateHasATryAgain(t *testing.T) {
	t.Parallel()
	var skew atomic.Int64
	f := newE2EFixtureClocks(t, time.Now, func() time.Time { return time.Now().Add(time.Duration(skew.Load())) }, false, 0, 0, nil)
	tok := f.registerAndLogin(t, "everystall").AccessToken
	events := startOrderEventStackKeeping(t, f.Pool, func(h string) bool {
		return orderEventStackHandler(h) && h != inventorysubscribers.HandlerReleaseOnOrderReopened
	})
	idOf := func(orderPath string) string { return strings.TrimPrefix(orderPath, "/api/v1/orders/orders/") }

	stalledReceipt := func(id string) bool {
		t.Helper()
		r := f.authedJSON(t, http.MethodGet, receiptsPath+"?page_size=100", tok, nil)
		var out ordersports.ListReceiptsResponse
		if r.status != http.StatusOK || json.Unmarshal(r.body, &out) != nil {
			t.Fatalf("list receipts: %d %s", r.status, r.body)
		}
		for _, it := range out.Items {
			if it.ID == id {
				return it.Stalled
			}
		}
		t.Fatalf("receipt %s is not in the list", id)
		return false
	}
	type scenario struct {
		route   string
		stalled func() bool
	}
	// A state is left waiting in two parts: what needs the events running, then (they are paused) what needs them not to.
	type state struct {
		running func()
		paused  func() scenario
	}
	var receiptCancelled, heldOrder, stockOrder, unansweredOrder string
	states := map[string]state{
		"token_pending": {paused: func() scenario {
			pendingOrder := ordersApprovedOrder(t, f, tok)
			o := readOrder(t, f, tok, idOf(pendingOrder))
			pending := recordReceipt(t, f, tok, ordersports.RecordReceiptRequest{CustomerLeadID: o.CustomerLeadID, AmountPaise: 25_000, Method: "upi",
				Reference: "UTR-" + uuid.NewString(), ReceivedOn: o.CreatedAt.UTC().Format(time.DateOnly), OrderID: idOf(pendingOrder)})
			return scenario{receiptsPath + "/" + pending + "/retry", func() bool { return stalledReceipt(pending) }}
		}},
		"token_held": {
			running: func() { heldOrder = ordersConfirmedOrder(t, f, tok) },
			paused: func() scenario {
				if r := f.authedJSON(t, http.MethodPost, heldOrder+"/pack", tok, ordersports.PackOrderRequest{CarrierName: "BlueDart", BoxCount: 1, WeightGrams: 100}); r.status != http.StatusOK {
					t.Fatalf("pack: %d %s", r.status, r.body)
				}
				if r := f.authedJSON(t, http.MethodPost, heldOrder+"/invoice", tok, nil); r.status != http.StatusOK {
					t.Fatalf("invoice: %d %s", r.status, r.body)
				}
				held := readOrder(t, f, tok, idOf(heldOrder)).Token.ReceiptID
				return scenario{receiptsPath + "/" + held + "/retry", func() bool { return stalledReceipt(held) }}
			},
		},
		"receipt_cancel": {
			running: func() { receiptCancelled = payToken(t, f, tok, idOf(ordersApprovedOrder(t, f, tok)), 25_000) },
			paused: func() scenario {
				if r := f.authedJSON(t, http.MethodPost, receiptsPath+"/"+receiptCancelled+"/cancellations", tok,
					ordersports.CancelReceiptRequest{Reason: "entered twice", Order: "back_to_quotation"}); r.status != http.StatusOK {
					t.Fatalf("cancel the receipt: %d %s", r.status, r.body)
				}
				return scenario{receiptsPath + "/" + receiptCancelled + "/cancellations/retry", func() bool { return stalledReceipt(receiptCancelled) }}
			},
		},
		"cancel_settlement": {paused: func() scenario {
			cancelled := ordersApprovedOrder(t, f, tok)
			if r := f.authedJSON(t, http.MethodPost, cancelled+"/cancel", tok, ordersports.CancelOrderRequest{Reason: "customer withdrew"}); r.status != http.StatusOK {
				t.Fatalf("cancel the order: %d %s", r.status, r.body)
			}
			return scenario{cancelled + "/cancellations/retry", func() bool {
				c := readOrder(t, f, tok, idOf(cancelled)).Cancellation
				return c != nil && c.Stalled
			}}
		}},
		"stock_release": {
			running: func() {
				stockOrder = ordersConfirmedOrder(t, f, tok)
				receipt := readOrder(t, f, tok, idOf(stockOrder)).Token.ReceiptID
				if r := f.authedJSON(t, http.MethodPost, receiptsPath+"/"+receipt+"/cancellations", tok,
					ordersports.CancelReceiptRequest{Reason: "the cheque came back", Order: "back_to_quotation"}); r.status != http.StatusOK {
					t.Fatalf("cancel the token receipt: %d %s", r.status, r.body)
				}
				waitFor(t, "the order goes back to quotation and waits for its stock release", func() bool {
					o := readOrder(t, f, tok, idOf(stockOrder))
					return o.State == "quotation_approved" && o.StockRelease != nil
				})
			},
			paused: func() scenario {
				return scenario{stockOrder + "/stock-releases/retry", func() bool {
					s := readOrder(t, f, tok, idOf(stockOrder)).StockRelease
					return s != nil && s.Stalled
				}}
			},
		},
		"stock_reservation": {paused: func() scenario {
			unansweredOrder = ordersApprovedOrder(t, f, tok)
			id := idOf(unansweredOrder)
			if r := f.authedJSON(t, http.MethodPost, unansweredOrder+"/confirm", tok, nil); r.status != http.StatusOK {
				t.Fatalf("confirm: %d %s", r.status, r.body)
			}
			return scenario{unansweredOrder + "/stock-reservations", func() bool {
				s := readOrder(t, f, tok, id).Stock
				return s != nil && s.Stalled
			}}
		}},
	}
	registered := map[string]string{}
	for _, s := range ordersports.StalledStates {
		registered[string(s.Cause)] = s.Retry
		if _, ok := states[string(s.Cause)]; !ok {
			t.Errorf("%q is a stalled state of ordersports.StalledStates with no scenario here: add its way out", s.Cause)
		}
	}
	for name := range states {
		if _, ok := registered[name]; !ok {
			t.Errorf("the scenario %q is no state of ordersports.StalledStates", name)
		}
	}
	if t.Failed() {
		return
	}

	for _, s := range ordersports.StalledStates {
		if r := states[string(s.Cause)].running; r != nil {
			r()
		}
	}
	events.pause()
	scenarios := make([]scenario, 0, len(ordersports.StalledStates))
	for _, s := range ordersports.StalledStates {
		sc := states[string(s.Cause)].paused()
		// the route the scenario tries is the state's own: {receiptId} / {orderId} filled in
		method, pattern, _ := strings.Cut(s.Retry, " ")
		tail := pattern[strings.LastIndex(pattern, "}")+1:]
		if method != http.MethodPost || !strings.HasSuffix(sc.route, tail) {
			t.Errorf("%s: the scenario tries %s, the state's retry is %s", s.Name, sc.route, s.Retry)
		}
		scenarios = append(scenarios, sc)
	}
	for i, sc := range scenarios {
		if sc.stalled() {
			t.Fatalf("%s: stalled before its time", ordersports.StalledStates[i].Name)
		}
	}
	skew.Store(int64(messaging.SagaStallAfter + time.Minute))
	for i, sc := range scenarios {
		name := ordersports.StalledStates[i].Name
		if !sc.stalled() {
			t.Errorf("%s: not stalled past the stall time", name)
			continue
		}
		if r := f.authedJSON(t, http.MethodPost, sc.route, tok, nil); r.status != http.StatusOK {
			t.Errorf("%s: Try again %s answered %d %s, want 200", name, sc.route, r.status, r.body)
		}
		if sc.stalled() {
			t.Errorf("%s: still stalled after Try again", name)
		}
	}
	events.resume()
}
