//go:build integration

// arch-test:no-timeout-needed — newHTTPFixtureAt / newHTTPChainFixture → startWiredPostgresForHTTP use
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context(), and every wait below is bounded by waitFor.
//
// arch-test:no-synctest — the token saga and the receipt cancel's order step run through the real outbox forwarder and
// routers against a real Postgres; virtual time cannot model that.
//

// Apply credit plan 2 Task 13, through the real server: receipts (money received, with or without bills, a token for an
// order), the application of a customer's credit to its bills and its reversal, a receipt's cancel with the person's
// choice for its order, the refund of money on account and its reversal, each write replayed once by its X-Command-Id,
// and the lead scope of every one of them; and Task 14's reads, the credit-application lists and a customer's credits.

package ports_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	inventorysubscribers "github.com/leadkart/leadkart-go/internal/inventory/ports/subscribers"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
	"github.com/leadkart/leadkart-go/internal/orders/orderstest"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// readReceipt is GET /orders/receipts/{receiptId}.
func readReceipt(t *testing.T, f hosttest.HTTPFixture, tok, id string) ordersports.ReceiptDto {
	t.Helper()
	r := f.AuthedJSON(t, http.MethodGet, hosttest.ReceiptsPath+"/"+id, tok, nil)
	var dto ordersports.ReceiptDto
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &dto) != nil {
		t.Fatalf("read the receipt: %d %s", r.Status, r.Body)
	}
	return dto
}

// A receipt set against an invoice as it is entered (the rest on account), and one with no bill at all (all on
// account): the invoice owes less by what was applied and counts it as applied in; each receipt keeps what is left on
// account; the customer's receipts list newest first, the token's included.
func TestHTTP_OrdersReceipt_WithAndWithoutBills(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "rctbills")
	tok := owner.AccessToken
	orderID := hosttest.InvoicedOrderID(t, f, tok, "RCT-BILLS")
	o := hosttest.ReadOrder(t, f, tok, orderID)
	before := hosttest.ReceivableOf(t, f, tok, o.InvoiceID)
	if before.OutstandingPaise < 2 {
		t.Fatalf("the invoice owes %d after its token, want more", before.OutstandingPaise)
	}
	applied := before.OutstandingPaise / 2

	withBill := hosttest.RecordReceipt(t, f, tok, ordersports.RecordReceiptRequest{CustomerLeadID: o.CustomerLeadID, AmountPaise: applied + 1_000, Method: "neft",
		Reference: "UTR-" + uuid.NewString(), Applications: []ordersports.ApplicationLineDto{{TargetKind: "invoice", TargetID: o.InvoiceID, AmountPaise: applied}}})
	if got := readReceipt(t, f, tok, withBill); got.OnAccountPaise != 1_000 || got.Earmark != "none" || got.AmountPaise != applied+1_000 {
		t.Fatalf("the receipt with a bill: %+v, want 1,000 on account", got.ReceiptRowDto)
	}
	after := hosttest.ReceivableOf(t, f, tok, o.InvoiceID)
	if after.OutstandingPaise != before.OutstandingPaise-applied || after.AppliedInPaise != before.AppliedInPaise+applied {
		t.Fatalf("the invoice after the receipt: outstanding %d applied in %d, want %d and %d", after.OutstandingPaise, after.AppliedInPaise,
			before.OutstandingPaise-applied, before.AppliedInPaise+applied)
	}

	noBill := hosttest.RecordReceipt(t, f, tok, ordersports.RecordReceiptRequest{CustomerLeadID: o.CustomerLeadID, AmountPaise: 7_000, Method: "cash"})
	if got := readReceipt(t, f, tok, noBill); got.OnAccountPaise != 7_000 || got.RefundedPaise != 0 {
		t.Fatalf("the receipt with no bill: %+v, want all on account", got.ReceiptRowDto)
	}
	if got := hosttest.ReceivableOf(t, f, tok, o.InvoiceID); got.OutstandingPaise != after.OutstandingPaise {
		t.Fatalf("a receipt on account moved the invoice: %d, want %d", got.OutstandingPaise, after.OutstandingPaise)
	}

	r := f.AuthedJSON(t, http.MethodGet, hosttest.ReceiptsPath+"?customer_lead_id="+o.CustomerLeadID+"&page_size=10", tok, nil)
	var list ordersports.ListReceiptsResponse
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &list) != nil {
		t.Fatalf("list the receipts: %d %s", r.Status, r.Body)
	}
	if len(list.Items) != 3 || list.Items[0].ID != noBill || list.Items[1].ID != withBill || list.Items[2].OrderID != orderID {
		t.Fatalf("the customer's receipts: %+v, want the two newest first, then the token", list.Items)
	}
	r = f.AuthedJSON(t, http.MethodGet, hosttest.ReceiptsPath+"?order_id="+orderID, tok, nil)
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &list) != nil || len(list.Items) != 1 || list.Items[0].Earmark != "applied" {
		t.Fatalf("the order's receipts: %d %s, want its token, applied", r.Status, r.Body)
	}
}

// creditApplicationIDs are the applications and reversals naming target, oldest first, as the caller lists them
// (GET /orders/credit-applications?target_id=, newest first; one page holds them).
func creditApplicationIDs(t *testing.T, f hosttest.HTTPFixture, tok, target string) []string {
	t.Helper()
	page := listCreditApplications(t, f, tok, "target_id="+target)
	ids := make([]string, 0, len(page.Items))
	for i := len(page.Items) - 1; i >= 0; i-- {
		ids = append(ids, page.Items[i].ID)
	}
	return ids
}

// listCreditApplications is one page of GET /orders/credit-applications?<filter>, requiring 200.
func listCreditApplications(t *testing.T, f hosttest.HTTPFixture, tok, filter string) ordersports.ListCreditApplicationsResponse {
	t.Helper()
	r := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/credit-applications?page_size=100&"+filter, tok, nil)
	var page ordersports.ListCreditApplicationsResponse
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &page) != nil {
		t.Fatalf("list the credit applications (%s): %d %s", filter, r.Status, r.Body)
	}
	return page
}

// An opening credit of 2,500 is set against the customer's two opening bills oldest first (1,000 clears the older, 1,500
// of the newer's 2,000): the answer is the credit as its GET, all applied out; the older bill owes nothing, the newer
// 500. Undoing the newer's application gives the credit 1,500 back and the newer owes 2,000 again; the answer is the
// credit again.
func TestHTTP_OrdersOpeningCreditAppliedOldestFirstThenUndone(t *testing.T) {
	t.Parallel()
	w := hosttest.NewOpeningReceivablesWorld(t, "opcredit")
	tok := w.Owner.AccessToken
	w.Commit(t, uuid.New(),
		orderscommand.ImportOpeningReceivableRow{Key: "C1|OLD-1", PartyKey: "C1", BillNumber: "OLD-1", BillDate: "2026-04-01", OpenAmount: "10"},
		orderscommand.ImportOpeningReceivableRow{Key: "C1|NEW-2", PartyKey: "C1", BillNumber: "NEW-2", BillDate: "2026-05-01", OpenAmount: "20"},
		orderscommand.ImportOpeningReceivableRow{Key: "C1#difference", PartyKey: "C1", Entry: "Opening difference", BillDate: "2026-06-01", OpenAmount: "-25"})
	ids := hosttest.OpeningIDs(t, w.F, w.Owner.TenantID)
	older, newer, credit := ids["OLD-1"], ids["NEW-2"], ids[""]
	if older == "" || newer == "" || credit == "" {
		t.Fatalf("the openings: %v", ids)
	}

	r := w.F.AuthedJSON(t, http.MethodPost, "/api/v1/orders/credit-applications", tok, ordersports.ApplyCreditRequest{PartyID: w.CustomerC1,
		SourceKind: "opening", SourceID: credit, Applications: []ordersports.ApplicationLineDto{
			{TargetKind: "opening", TargetID: older, AmountPaise: 1_000}, {TargetKind: "opening", TargetID: newer, AmountPaise: 1_500}}})
	var src ordersports.OpeningReceivableDto
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &src) != nil || src.ID != credit || src.AppliedOutPaise != 2_500 || src.OutstandingPaise != 0 {
		t.Fatalf("apply: %d %s, want the credit, 2,500 applied out, nothing left", r.Status, r.Body)
	}
	opening := func(id string) ordersports.OpeningReceivableDto {
		t.Helper()
		x := w.F.AuthedJSON(t, http.MethodGet, "/api/v1/orders/opening-receivables/"+id, tok, nil)
		var dto ordersports.OpeningReceivableDto
		if x.Status != http.StatusOK || json.Unmarshal(x.Body, &dto) != nil {
			t.Fatalf("read opening %s: %d %s", id, x.Status, x.Body)
		}
		return dto
	}
	if o, n := opening(older), opening(newer); o.OutstandingPaise != 0 || o.AppliedInPaise != 1_000 || n.OutstandingPaise != 500 {
		t.Fatalf("after the apply: older %+v, newer %+v", o, n)
	}

	apps := creditApplicationIDs(t, w.F, tok, newer)
	if len(apps) != 1 {
		t.Fatalf("the newer bill's applications: %v", apps)
	}
	r = w.F.AuthedJSON(t, http.MethodPost, "/api/v1/orders/credit-applications/"+apps[0]+"/reversals", tok, ordersports.ReasonRequest{Reason: "wrong bill"})
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &src) != nil || src.ID != credit || src.AppliedOutPaise != 1_000 || src.OutstandingPaise != -1_500 {
		t.Fatalf("reverse: %d %s, want the credit holding 1,500 again", r.Status, r.Body)
	}
	if n := opening(newer); n.OutstandingPaise != 2_000 || n.AppliedInPaise != 0 {
		t.Fatalf("the newer bill after the reversal: %+v, want 2,000 owed again", n)
	}
	r = w.F.AuthedJSON(t, http.MethodPost, "/api/v1/orders/credit-applications/"+apps[0]+"/reversals", tok, ordersports.ReasonRequest{Reason: "again"})
	if r.Status != http.StatusConflict || hosttest.ErrorCode(t, r.Body) != "already_reversed" {
		t.Fatalf("a second reversal: %d %s, want 409 already_reversed", r.Status, r.Body)
	}
}

// A token receipt of a token_paid order is cancelled with the person's choice for its order: keep is not offered there
// (409 order_choice_not_allowed, nothing written); back_to_quotation answers the cancelled receipt with its order step
// pending, the order goes back to quotation_approved by event, and the step then reads applied. The event path is
// paused across the cancel, so its answer is the pending step and never a race with the order's.
func TestHTTP_OrdersReceiptCancellationWithOrderChoice(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	tok := f.RegisterAndLogin(t, "rctcancel").AccessToken
	events := hosttest.StartOrderEventStack(t, f.Pool)
	orderPath := hosttest.OrdersApprovedOrder(t, f, tok)
	orderID := orderPath[len("/api/v1/orders/orders/"):]
	token := hosttest.PayToken(t, f, tok, orderID, 25_000)
	cancel := hosttest.ReceiptsPath + "/" + token + "/cancellations"
	if got := readReceipt(t, f, tok, token).Cancel; len(got.OrderChoices) != 2 || got.OrderChoices[0] != "back_to_quotation" ||
		got.OrderChoices[1] != "cancel_order" || got.Refusal != "" || got.Money == nil || len(got.Money.Choices) != 0 {
		t.Fatalf("the cancel offered on a token_paid order's token: %+v, want back_to_quotation and cancel_order, nothing else held", got)
	}

	r := f.AuthedJSON(t, http.MethodPost, cancel, tok, ordersports.CancelReceiptRequest{Reason: "entered twice", Order: "keep"})
	if r.Status != http.StatusConflict || hosttest.ErrorCode(t, r.Body) != "order_choice_not_allowed" {
		t.Fatalf("keep on a token_paid order: %d %s, want 409 order_choice_not_allowed", r.Status, r.Body)
	}
	if got := readReceipt(t, f, tok, token); got.CancelledAt != nil {
		t.Fatalf("the refused cancel cancelled the receipt: %+v", got.ReceiptRowDto)
	}

	events.Pause() // the receipt_cancelled event stays in the outbox until the answer is read
	r = f.AuthedJSON(t, http.MethodPost, cancel, tok, ordersports.CancelReceiptRequest{Reason: "entered twice", Order: "back_to_quotation"})
	var dto ordersports.ReceiptDto
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &dto) != nil || dto.CancelledAt == nil || dto.CancelReason != "entered twice" {
		t.Fatalf("cancel: %d %s", r.Status, r.Body)
	}
	if dto.OrderEffect == nil || dto.OrderEffect.Status != "pending" {
		t.Fatalf("the cancel's order step: %+v, want pending", dto.OrderEffect)
	}
	if got := hosttest.ReadOrder(t, f, tok, orderID).State; got != "token_paid" {
		t.Fatalf("the order before the event: %s, want token_paid", got)
	}
	events.Resume()
	hosttest.WaitFor(t, "the order goes back to quotation", func() bool { return hosttest.ReadOrder(t, f, tok, orderID).State == "quotation_approved" })
	hosttest.WaitFor(t, "the order step reads applied", func() bool {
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
func TestHTTP_OrdersAdvanceRefund(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "rctrefund")
	tok := owner.AccessToken
	lead := f.SeedLeadAssignedTo(t, owner.TenantID, uuid.NewString())
	id := hosttest.RecordReceipt(t, f, tok, ordersports.RecordReceiptRequest{CustomerLeadID: lead, AmountPaise: 10_000, Method: "neft"})

	r := f.AuthedJSON(t, http.MethodPost, hosttest.ReceiptsPath+"/"+id+"/refunds", tok, ordersports.RefundAdvanceRequest{AmountPaise: 4_000, Method: "neft",
		RefundedOn: hosttest.BusinessToday()})
	var refund ordersports.CreatedNumberResponse
	if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &refund) != nil || refund.Number != "RFD-0001" {
		t.Fatalf("refund: %d %s, want 201 RFD-0001", r.Status, r.Body)
	}
	if got := readReceipt(t, f, tok, id); got.OnAccountPaise != 6_000 || got.RefundedPaise != 4_000 || len(got.Refunds) != 1 {
		t.Fatalf("after the refund: %+v", got)
	}

	reverse := "/api/v1/orders/advance-refunds/" + refund.ID + "/reversals"
	r = f.AuthedJSON(t, http.MethodPost, reverse, tok, ordersports.ReasonRequest{Reason: "paid twice"})
	var dto ordersports.ReceiptDto
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &dto) != nil || dto.ID != id || dto.OnAccountPaise != 10_000 || dto.RefundedPaise != 0 {
		t.Fatalf("reverse: %d %s, want the receipt with its money on account again", r.Status, r.Body)
	}
	if len(dto.Refunds) != 2 || dto.Refunds[0].ReversedByID == "" || dto.Refunds[1].ReversesID != refund.ID || dto.Refunds[1].Number != "" {
		t.Fatalf("the refunds after the reversal: %+v", dto.Refunds)
	}
	if r = f.AuthedJSON(t, http.MethodPost, reverse, tok, ordersports.ReasonRequest{Reason: "again"}); r.Status != http.StatusConflict ||
		hosttest.ErrorCode(t, r.Body) != "already_reversed" {
		t.Fatalf("a second reversal: %d %s, want 409 already_reversed", r.Status, r.Body)
	}
	r = f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/advance-refunds/"+dto.Refunds[1].ID+"/reversals", tok, ordersports.ReasonRequest{Reason: "x"})
	if r.Status != http.StatusConflict || hosttest.ErrorCode(t, r.Body) != "reversal_not_reversible" {
		t.Fatalf("a reversal of the reversal: %d %s, want 409 reversal_not_reversible", r.Status, r.Body)
	}
}

// Every credit write, sent twice under one X-Command-Id, writes once and answers the second time with the first answer,
// marked as a replay: a receipt, an application, its reversal, a receipt's cancel, a refund and its reversal.
func TestHTTP_OrdersCreditWrites_ReplayWritesOnce(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewHTTPChainFixture(t, nil)
	owner := f.RegisterAndLogin(t, "rctreplay")
	tok := owner.AccessToken
	lead := f.SeedLeadAssignedTo(t, owner.TenantID, uuid.NewString())
	today := hosttest.BusinessToday()
	send := func(path string, body any, commandID string) hosttest.HttpResp {
		t.Helper()
		return f.DoWithHeaders(t, http.MethodPost, path, tok, body, map[string]string{"X-Forwarded-For": "198.51.100.78", "X-Command-Id": commandID})
	}
	once := func(stage, path string, body any, status int) hosttest.HttpResp {
		t.Helper()
		id := uuid.NewString()
		first := send(path, body, id)
		if first.Status != status || first.Header.Get("X-Idempotent-Replay") != "" {
			t.Fatalf("%s: first call %d replay=%q %s, want a fresh %d", stage, first.Status, first.Header.Get("X-Idempotent-Replay"), first.Body, status)
		}
		again := send(path, body, id)
		if again.Status != status || again.Header.Get("X-Idempotent-Replay") != "true" || string(again.Body) != string(first.Body) {
			t.Fatalf("%s: the retry %d replay=%q %s, want the first answer replayed", stage, again.Status, again.Header.Get("X-Idempotent-Replay"), again.Body)
		}
		return first
	}
	count := func() int {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodGet, hosttest.ReceiptsPath+"?customer_lead_id="+lead, tok, nil)
		var list ordersports.ListReceiptsResponse
		if r.Status != http.StatusOK || json.Unmarshal(r.Body, &list) != nil {
			t.Fatalf("list: %d %s", r.Status, r.Body)
		}
		return len(list.Items)
	}

	recorded := hosttest.DecodeInto[ordersports.CreatedNumberResponse](t, once("record a receipt", hosttest.ReceiptsPath,
		ordersports.RecordReceiptRequest{CustomerLeadID: lead, AmountPaise: 10_000, Method: "upi", ReceivedOn: today}, http.StatusCreated).Body)
	if n := count(); n != 1 {
		t.Fatalf("receipts after a replayed record: %d, want 1", n)
	}
	source := hosttest.DecodeInto[ordersports.CreatedNumberResponse](t, once("record a second receipt", hosttest.ReceiptsPath,
		ordersports.RecordReceiptRequest{CustomerLeadID: lead, AmountPaise: 5_000, Method: "upi", ReceivedOn: today}, http.StatusCreated).Body)

	refunded := hosttest.DecodeInto[ordersports.CreatedNumberResponse](t, once("refund", hosttest.ReceiptsPath+"/"+recorded.ID+"/refunds",
		ordersports.RefundAdvanceRequest{AmountPaise: 1_000, Method: "neft", RefundedOn: today}, http.StatusCreated).Body)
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
	once("cancel", hosttest.ReceiptsPath+"/"+source.ID+"/cancellations", ordersports.CancelReceiptRequest{Reason: "entered twice"}, http.StatusOK)
	if got := readReceipt(t, f, tok, source.ID); got.CancelledAt == nil {
		t.Fatal("the replayed cancel did not cancel the receipt")
	}
}

// postOpeningBill posts one opening bill of the customer lead owing paise (an old-books bill dated 2026-04-10), as the
// importer posts it, and returns its id.
func postOpeningBill(t *testing.T, f hosttest.HTTPFixture, owner hosttest.RegisteredTenant, lead string, owing int64) string {
	t.Helper()
	tid := tenancy.ID(owner.TenantID)
	bill, err := openingreceivable.New(openingreceivable.NewInput{ID: openingreceivable.ID(uuid.NewString()), TenantID: tid, CustomerLeadID: lead,
		Kind: openingreceivable.KindBill, Number: "OB-" + uuid.NewString()[:8], BillDate: time.Date(2026, 4, 10, 0, 0, 0, 0, time.UTC), TermsDays: 30,
		OpenPaise: owing, ImportID: uuid.NewString(), Actor: memberid.ID(owner.MembershipID), Now: time.Now().UTC()})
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
func TestHTTP_OrdersCreditWrites_UnknownCustomerForTheWholeCompany(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "rctghost")
	known := f.SeedLeadAssignedTo(t, owner.TenantID, uuid.NewString())
	src := hosttest.RecordReceipt(t, f, owner.AccessToken, ordersports.RecordReceiptRequest{CustomerLeadID: known, AmountPaise: 1_000, Method: "upi"})
	opening := postOpeningBill(t, f, owner, known, 500)
	ghost := uuid.NewString()
	for _, c := range []struct {
		name, path string
		body       any
	}{
		{"record", hosttest.ReceiptsPath, ordersports.RecordReceiptRequest{CustomerLeadID: ghost, AmountPaise: 1_000, Method: "upi", ReceivedOn: hosttest.BusinessToday()}},
		{"apply", "/api/v1/orders/credit-applications", ordersports.ApplyCreditRequest{PartyID: ghost, SourceKind: "receipt", SourceID: src,
			AppliedOn: hosttest.BusinessToday(), Applications: []ordersports.ApplicationLineDto{{TargetKind: "opening", TargetID: opening, AmountPaise: 100}}}},
		{"cheque", "/api/v1/orders/cheques", ordersports.RecordChequeRequest{CustomerLeadID: ghost, Number: "000321", DraweeBank: "HDFC Bank",
			DrawerName: "Ghost", AmountPaise: 1_000, ChequeDate: hosttest.BusinessToday(), ReceivedOn: hosttest.BusinessToday()}},
		{"cheque series", "/api/v1/orders/cheque-series", ordersports.RecordChequeSeriesRequest{CustomerLeadID: ghost, DraweeBank: "HDFC Bank",
			DrawerName: "Ghost", ReceivedOn: hosttest.BusinessToday(), Cheques: []ordersports.ChequeSeriesItem{{Number: "000322", ChequeDate: hosttest.BusinessToday(), AmountPaise: 1_000}}}},
	} {
		if r := f.AuthedJSON(t, http.MethodPost, c.path, owner.AccessToken, c.body); r.Status != http.StatusNotFound || hosttest.ErrorCode(t, r.Body) != "lead_not_found" {
			t.Errorf("%s for a customer not there: %d %s, want 404 lead_not_found", c.name, r.Status, r.Body)
		}
	}
	r := f.AuthedJSON(t, http.MethodGet, hosttest.ReceiptsPath, owner.AccessToken, nil)
	var list ordersports.ListReceiptsResponse
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &list) != nil || len(list.Items) != 1 || list.Items[0].ID != src {
		t.Fatalf("the owner's receipts: %d %s, want only the known customer's", r.Status, r.Body)
	}
	if got := readReceipt(t, f, owner.AccessToken, src); got.OnAccountPaise != 1_000 {
		t.Fatalf("the refused apply moved the receipt: %+v", got.ReceiptRowDto)
	}
}

// Outside the caller's lead scope (ADR 0075): the receipts list omits a receipt, its GET is 404, and every credit write
// is 404 before any 409 or 422 (each body below would be refused otherwise) and writes nothing.
func TestHTTP_OrdersReceipts_LeadScope(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "rctscope")
	p := permission.IdentityPermissions.Orders
	rep := f.CreateMember(t, owner, "rep")
	f.AssignRole(t, owner.AccessToken, rep.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	f.GrantOverrides(t, owner.AccessToken, rep.MembershipID, []string{p.Payments.Record, p.Payments.Read}, nil)
	repTok := f.LoginToken(t, rep.Email, rep.Password)

	other := f.SeedLeadAssignedTo(t, owner.TenantID, uuid.NewString())
	mine := f.SeedLeadAssignedTo(t, owner.TenantID, rep.MembershipID)
	theirs := hosttest.RecordReceipt(t, f, owner.AccessToken, ordersports.RecordReceiptRequest{CustomerLeadID: other, AmountPaise: 10_000, Method: "upi"})
	own := hosttest.RecordReceipt(t, f, repTok, ordersports.RecordReceiptRequest{CustomerLeadID: mine, AmountPaise: 1_000, Method: "upi"})
	r := f.AuthedJSON(t, http.MethodPost, hosttest.ReceiptsPath+"/"+theirs+"/refunds", owner.AccessToken, ordersports.RefundAdvanceRequest{AmountPaise: 1_000,
		Method: "neft", RefundedOn: hosttest.BusinessToday()})
	refund := hosttest.DecodeInto[ordersports.CreatedNumberResponse](t, r.Body)
	opening := postOpeningBill(t, f, owner, other, 3_000)
	r = f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/credit-applications", owner.AccessToken, ordersports.ApplyCreditRequest{PartyID: other,
		SourceKind: "receipt", SourceID: theirs, Applications: []ordersports.ApplicationLineDto{{TargetKind: "opening", TargetID: opening, AmountPaise: 1_000}}})
	if r.Status != http.StatusOK {
		t.Fatalf("the owner applies: %d %s", r.Status, r.Body)
	}
	app := creditApplicationIDs(t, f, owner.AccessToken, opening)[0]

	r = f.AuthedJSON(t, http.MethodGet, hosttest.ReceiptsPath, repTok, nil)
	var list ordersports.ListReceiptsResponse
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &list) != nil || len(list.Items) != 1 || list.Items[0].CustomerLeadID != mine {
		t.Fatalf("the rep's list: %d %s, want only their customer's receipt", r.Status, r.Body)
	}
	if r = f.AuthedJSON(t, http.MethodGet, hosttest.ReceiptsPath+"/"+theirs, repTok, nil); r.Status != http.StatusNotFound || hosttest.ErrorCode(t, r.Body) != "receipt_not_found" {
		t.Fatalf("GET another's receipt: %d %s, want 404 receipt_not_found", r.Status, r.Body)
	}
	today := hosttest.BusinessToday()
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
		{"record", hosttest.ReceiptsPath, ordersports.RecordReceiptRequest{CustomerLeadID: other, AmountPaise: 1_000, Method: "order_transfer", ReceivedOn: today},
			404, "lead_not_found", ""},
		{"apply", "/api/v1/orders/credit-applications", ordersports.ApplyCreditRequest{PartyID: other, SourceKind: "receipt", SourceID: theirs,
			Applications: lines(opening, 999_999)}, 404, "lead_not_found", ""},
		{"reverse", "/api/v1/orders/credit-applications/" + app + "/reversals", ordersports.ReasonRequest{Reason: ""}, 404, "credit_application_not_found", ""},
		{"cancel", hosttest.ReceiptsPath + "/" + theirs + "/cancellations", ordersports.CancelReceiptRequest{Reason: "x", Order: "keep"}, 404, "receipt_not_found", ""},
		{"refund", hosttest.ReceiptsPath + "/" + theirs + "/refunds", ordersports.RefundAdvanceRequest{AmountPaise: 999_999, Method: "neft", RefundedOn: today},
			404, "receipt_not_found", ""},
		{"refund reversal", "/api/v1/orders/advance-refunds/" + refund.ID + "/reversals", ordersports.ReasonRequest{Reason: ""}, 404,
			"advance_refund_not_found", ""},
		// review M4: the probe answers first whenever the ids it needs parse, whatever else the body gets wrong (a date
		// missing or malformed, a field the command refuses)
		{"record without its date", hosttest.ReceiptsPath, ordersports.RecordReceiptRequest{CustomerLeadID: other, AmountPaise: 1_000, Method: "upi"},
			404, "lead_not_found", ""},
		{"record with a malformed date", hosttest.ReceiptsPath, ordersports.RecordReceiptRequest{CustomerLeadID: other, AmountPaise: 1_000, Method: "upi",
			ReceivedOn: "01/12/2026"}, 404, "lead_not_found", ""},
		{"refund without its date", hosttest.ReceiptsPath + "/" + theirs + "/refunds", ordersports.RefundAdvanceRequest{AmountPaise: 1, Method: "neft"},
			404, "receipt_not_found", ""},
		{"cancel with a malformed refund date", hosttest.ReceiptsPath + "/" + theirs + "/cancellations", ordersports.CancelReceiptRequest{Reason: "x",
			Order: "cancel_order", Money: "refund", Refund: &ordersports.RefundInstruction{Method: "neft", RefundedOn: "tomorrow"}}, 404, "receipt_not_found", ""},
		{"apply with a malformed date", "/api/v1/orders/credit-applications", ordersports.ApplyCreditRequest{PartyID: other, SourceKind: "receipt",
			SourceID: theirs, AppliedOn: "yesterday", Applications: lines(opening, 1)}, 404, "lead_not_found", ""},
		// only a body that cannot name what the probe reads answers its 422 first
		{"record naming no customer", hosttest.ReceiptsPath, ordersports.RecordReceiptRequest{CustomerLeadID: "not-a-lead", AmountPaise: 1_000, Method: "upi",
			ReceivedOn: today}, 422, "validation_failed", "customer_lead_id"},
		{"record naming no order", hosttest.ReceiptsPath, ordersports.RecordReceiptRequest{CustomerLeadID: other, AmountPaise: 1_000, Method: "upi",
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
		{"record against another's bill", hosttest.ReceiptsPath, ordersports.RecordReceiptRequest{CustomerLeadID: mine, AmountPaise: 1_000, Method: "upi",
			ReceivedOn: today, Applications: lines(opening, 1)}, 404, "credit_target_not_found", "applications[0].target_id"},
	} {
		r := f.AuthedJSON(t, http.MethodPost, c.path, repTok, c.body)
		var got struct {
			Error  string              `json:"error"`
			Errors map[string][]string `json:"errors"`
		}
		if r.Status != c.status || json.Unmarshal(r.Body, &got) != nil || got.Error != c.code {
			t.Errorf("%s outside the scope: %d %s, want %d %s", c.name, r.Status, r.Body, c.status, c.code)
			continue
		}
		if _, named := got.Errors[c.field]; c.field != "" && !named {
			t.Errorf("%s outside the scope: %s, want errors[%q]", c.name, r.Body, c.field)
		}
	}
	// a customer the caller sees is another customer's: not_same_party stays (the owner sees both)
	r = f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/credit-applications", owner.AccessToken, ordersports.ApplyCreditRequest{PartyID: mine,
		SourceKind: "receipt", SourceID: theirs, Applications: lines(opening, 1)})
	if r.Status != http.StatusUnprocessableEntity || hosttest.ErrorCode(t, r.Body) != "not_same_party" {
		t.Errorf("the owner applies another customer's receipt: %d %s, want 422 not_same_party", r.Status, r.Body)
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
		if r := f.AuthedJSON(t, http.MethodGet, c.path, repTok, nil); r.Status != http.StatusNotFound || hosttest.ErrorCode(t, r.Body) != c.code {
			t.Errorf("GET %s outside the scope: %d %s, want 404 %s", c.path, r.Status, r.Body, c.code)
		}
	}
	if page := listCreditApplications(t, f, owner.AccessToken, "source_id="+theirs); len(page.Items) != 1 || page.Items[0].ID != app {
		t.Errorf("the owner lists the receipt's applications: %+v, want the one applied", page.Items)
	}
	if page := listCreditApplications(t, f, repTok, "party_id="+mine); len(page.Items) != 0 || page.HasMore {
		t.Errorf("the rep lists their customer's applications: %+v, want none", page)
	}
	r = f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/customers/"+mine+"/credits", repTok, nil)
	var credits ordersports.CustomerCreditsDto
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &credits) != nil || credits.CreditToApplyPaise != 1_000 || len(credits.Credits) != 1 ||
		credits.Credits[0].SourceID != own {
		t.Errorf("the rep reads their customer's credits: %d %s, want the receipt's 1,000", r.Status, r.Body)
	}
}

// Task 14, through the real server: a customer's receipts on account and an application of one to an opening bill. The
// three lists (the customer's, the receipt's, the bill's) answer the application with both numbers; exactly one filter,
// each a UUID. The customer's credits list each receipt's money on account, oldest first, and their sum is the
// customer account's credit to apply.
func TestHTTP_OrdersCreditReads(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "creditreads")
	tok := owner.AccessToken
	lead := f.SeedLeadAssignedTo(t, owner.TenantID, uuid.NewString())
	today, err := time.Parse(time.DateOnly, hosttest.BusinessToday())
	if err != nil {
		t.Fatal(err)
	}
	yesterday := today.AddDate(0, 0, -1).Format(time.DateOnly)
	older := hosttest.RecordReceipt(t, f, tok, ordersports.RecordReceiptRequest{CustomerLeadID: lead, AmountPaise: 10_000, Method: "neft", ReceivedOn: yesterday})
	newer := hosttest.RecordReceipt(t, f, tok, ordersports.RecordReceiptRequest{CustomerLeadID: lead, AmountPaise: 5_000, Method: "upi"})
	opening := postOpeningBill(t, f, owner, lead, 3_000)
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/credit-applications", tok, ordersports.ApplyCreditRequest{PartyID: lead, SourceKind: "receipt",
		SourceID: older, Applications: []ordersports.ApplicationLineDto{{TargetKind: "opening", TargetID: opening, AmountPaise: 2_000}}})
	if r.Status != http.StatusOK {
		t.Fatalf("apply: %d %s", r.Status, r.Body)
	}
	r = f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/opening-receivables/"+opening, tok, nil)
	bill := hosttest.DecodeInto[ordersports.OpeningReceivableDto](t, r.Body)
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
		if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/credit-applications"+c.query, tok, nil); r.Status != c.status || hosttest.ErrorCode(t, r.Body) != c.code {
			t.Errorf("list %q: %d %s, want %d %s", c.query, r.Status, r.Body, c.status, c.code)
		}
	}

	r = f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/customers/"+lead+"/credits", tok, nil)
	credits := hosttest.DecodeInto[ordersports.CustomerCreditsDto](t, r.Body)
	want := []ordersports.CustomerCreditDto{
		{SourceKind: "receipt", SourceID: older, Number: olderNumber, Date: yesterday, AvailablePaise: 8_000},
		{SourceKind: "receipt", SourceID: newer, Number: readReceipt(t, f, tok, newer).Number, Date: hosttest.BusinessToday(), AvailablePaise: 5_000},
	}
	if r.Status != http.StatusOK || credits.CreditToApplyPaise != 13_000 || len(credits.Credits) != 2 || credits.Credits[0] != want[0] ||
		credits.Credits[1] != want[1] {
		t.Fatalf("the customer's credits: %d %s, want %+v summing 13,000", r.Status, r.Body, want)
	}
	r = f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/customer-accounts/"+lead, tok, nil)
	if account := hosttest.DecodeInto[ordersports.CustomerAccountDto](t, r.Body); r.Status != http.StatusOK || account.CreditToApplyPaise != credits.CreditToApplyPaise {
		t.Errorf("the customer account: %d %s, want credit_to_apply_paise %d", r.Status, r.Body, credits.CreditToApplyPaise)
	}
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/customers/not-a-lead/credits", tok, nil); r.Status != http.StatusBadRequest ||
		hosttest.ErrorCode(t, r.Body) != "invalid_id" {
		t.Errorf("credits of no UUID: %d %s, want 400 invalid_id", r.Status, r.Body)
	}
}

// A token_paid order reads the money it holds and the choices its cancel accepts (AC3b item 1): the token receipt, its
// amount, keep_as_advance and refund; a cancel that names a choice from the list is accepted, and once cancelled the
// order holds nothing a cancel decides, so the read has no held money.
func TestHTTP_OrdersReadsHeldMoneyAndItsCancelChoices(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	tok := f.RegisterAndLogin(t, "heldmoney").AccessToken
	orderPath := hosttest.OrdersApprovedOrder(t, f, tok)
	orderID := orderPath[len("/api/v1/orders/orders/"):]
	if got := hosttest.ReadOrder(t, f, tok, orderID); got.HeldMoney != nil {
		t.Fatalf("an order that holds nothing: held_money %+v, want absent", got.HeldMoney)
	}
	token := hosttest.PayToken(t, f, tok, orderID, 25_000)
	held := hosttest.ReadOrder(t, f, tok, orderID).HeldMoney
	if held == nil || held.AmountPaise != 25_000 || len(held.Receipts) != 1 || held.Receipts[0].ID != token ||
		held.Receipts[0].AmountPaise != 25_000 || held.Receipts[0].Number == "" || held.BlockedBy != "" ||
		len(held.Choices) != 2 || held.Choices[0] != "keep_as_advance" || held.Choices[1] != "refund" {
		t.Fatalf("held money: %+v", held)
	}
	r := f.AuthedJSON(t, http.MethodPost, orderPath+"/cancel", tok, ordersports.CancelOrderRequest{Reason: "customer left", Money: held.Choices[0]})
	if r.Status != http.StatusOK && r.Status != http.StatusNoContent {
		t.Fatalf("cancel with a listed choice: %d %s", r.Status, r.Body)
	}
	if got := hosttest.ReadOrder(t, f, tok, orderID); got.State != "cancelled" || got.HeldMoney != nil {
		t.Fatalf("after the cancel: state %s held_money %+v, want cancelled and absent", got.State, got.HeldMoney)
	}
}

// AC3b B: "Try again" of a step that did not finish. A token receipt the order has not answered (its events paused) is sent
// to the order again: 200 the receipt, still pending; once the order answered, nothing is pending (409 not_pending). A
// cancelled order whose settlement has not run is asked again from what the order kept; once settled, 409 not_pending, and
// an order that is not cancelled has nothing to retry. The notice of a receipt cancel's order step that did not fail has
// nothing to dismiss, and a reason outside 10 to 500 characters is refused before anything is written.
func TestHTTP_OrdersTryAgainOfAStalledStep(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	tok := f.RegisterAndLogin(t, "tryagain").AccessToken
	events := hosttest.StartOrderEventStack(t, f.Pool)
	orderPath := hosttest.OrdersApprovedOrder(t, f, tok)
	orderID := orderPath[len("/api/v1/orders/orders/"):]
	o := hosttest.ReadOrder(t, f, tok, orderID)

	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/orders/"+orderID+"/cancellations/retry", tok, nil); r.Status != http.StatusConflict || hosttest.ErrorCode(t, r.Body) != "not_pending" {
		t.Fatalf("retry the cancellation of an order that is not cancelled: %d %s, want 409 not_pending", r.Status, r.Body)
	}

	events.Pause()
	token := hosttest.RecordReceipt(t, f, tok, ordersports.RecordReceiptRequest{CustomerLeadID: o.CustomerLeadID, AmountPaise: 25_000, Method: "upi",
		Reference: "UTR-" + uuid.NewString(), ReceivedOn: o.CreatedAt.UTC().Format(time.DateOnly), OrderID: orderID})
	retry := hosttest.ReceiptsPath + "/" + token + "/retry"
	r := f.AuthedJSON(t, http.MethodPost, retry, tok, nil)
	var dto ordersports.ReceiptDto
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &dto) != nil || dto.Earmark != "pending" {
		t.Fatalf("retry the token the order has not answered: %d %s, want 200 pending", r.Status, r.Body)
	}
	events.Resume()
	hosttest.WaitFor(t, "the order takes the token once", func() bool {
		d := hosttest.ReadOrder(t, f, tok, orderID)
		return d.State == "token_paid" && d.Token != nil && d.Token.Earmark == "held"
	})
	if r := f.AuthedJSON(t, http.MethodPost, retry, tok, nil); r.Status != http.StatusConflict || hosttest.ErrorCode(t, r.Body) != "not_pending" {
		t.Fatalf("retry a token the order answered: %d %s, want 409 not_pending", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPost, hosttest.ReceiptsPath+"/"+uuid.NewString()+"/retry", tok, nil); r.Status != http.StatusNotFound {
		t.Fatalf("retry a receipt that is not there: %d %s, want 404", r.Status, r.Body)
	}

	events.Pause()
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/orders/"+orderID+"/cancel", tok,
		ordersports.CancelOrderRequest{Reason: "customer withdrew", Money: "keep_as_advance"}); r.Status != http.StatusOK {
		t.Fatalf("cancel the order: %d %s", r.Status, r.Body)
	}
	cancelRetry := "/api/v1/orders/orders/" + orderID + "/cancellations/retry"
	r = f.AuthedJSON(t, http.MethodPost, cancelRetry, tok, nil)
	var again ordersports.OrderDto
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &again) != nil || again.Cancellation == nil || again.Cancellation.Settlement != "pending" {
		t.Fatalf("retry the cancellation before it settled: %d %s, want 200 pending", r.Status, r.Body)
	}
	events.Resume()
	hosttest.WaitFor(t, "the settlement runs once", func() bool {
		c := hosttest.ReadOrder(t, f, tok, orderID).Cancellation
		return c != nil && c.Settlement == "settled" && c.KeptPaise == 25_000
	})
	if r := f.AuthedJSON(t, http.MethodPost, cancelRetry, tok, nil); r.Status != http.StatusConflict || hosttest.ErrorCode(t, r.Body) != "not_pending" {
		t.Fatalf("retry a settled cancellation: %d %s, want 409 not_pending", r.Status, r.Body)
	}

	dismiss := hosttest.ReceiptsPath + "/" + token + "/effect-dismissals"
	if r := f.AuthedJSON(t, http.MethodPost, dismiss, tok, ordersports.DismissOrderEffectRequest{Reason: "short"}); r.Status != http.StatusUnprocessableEntity {
		t.Fatalf("dismiss with a short reason: %d %s, want 422", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPost, dismiss, tok, ordersports.DismissOrderEffectRequest{Reason: "The order was fixed by hand."}); r.Status != http.StatusConflict || hosttest.ErrorCode(t, r.Body) != "not_pending" {
		t.Fatalf("dismiss a receipt with no failed step: %d %s, want 409 not_pending", r.Status, r.Body)
	}
}

// AC3b part 3: "Try again" of a receipt cancel the order has not answered. With the order's events paused the cancelled receipt
// reads its step pending; the retry sends the cancel's word again (200 the receipt, still pending), and when the events run the
// order takes the cancel once (the same step twice in the outbox applies once) and the retry then has nothing pending
// (409 not_pending). A receipt that was not cancelled and one that is not there have nothing to try again.
func TestHTTP_OrdersTryAgainOfAReceiptCancel(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	tok := f.RegisterAndLogin(t, "rctcanretry").AccessToken
	events := hosttest.StartOrderEventStack(t, f.Pool)
	orderPath := hosttest.OrdersApprovedOrder(t, f, tok)
	orderID := orderPath[len("/api/v1/orders/orders/"):]
	token := hosttest.PayToken(t, f, tok, orderID, 25_000)
	retry := hosttest.ReceiptsPath + "/" + token + "/cancellations/retry"

	if r := f.AuthedJSON(t, http.MethodPost, retry, tok, nil); r.Status != http.StatusConflict || hosttest.ErrorCode(t, r.Body) != "not_pending" {
		t.Fatalf("retry the cancel of a receipt that was not cancelled: %d %s, want 409 not_pending", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPost, hosttest.ReceiptsPath+"/"+uuid.NewString()+"/cancellations/retry", tok, nil); r.Status != http.StatusNotFound {
		t.Fatalf("retry the cancel of a receipt that is not there: %d %s, want 404", r.Status, r.Body)
	}

	events.Pause()
	if r := f.AuthedJSON(t, http.MethodPost, hosttest.ReceiptsPath+"/"+token+"/cancellations", tok,
		ordersports.CancelReceiptRequest{Reason: "entered twice", Order: "back_to_quotation"}); r.Status != http.StatusOK {
		t.Fatalf("cancel the receipt: %d %s", r.Status, r.Body)
	}
	r := f.AuthedJSON(t, http.MethodPost, retry, tok, nil)
	var dto ordersports.ReceiptDto
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &dto) != nil || dto.OrderEffect == nil || dto.OrderEffect.Status != "pending" {
		t.Fatalf("retry the cancel before the order answered: %d %s, want 200 with the step pending", r.Status, r.Body)
	}
	events.Resume()
	hosttest.WaitFor(t, "the order goes back to quotation once", func() bool {
		e := readReceipt(t, f, tok, token).OrderEffect
		return hosttest.ReadOrder(t, f, tok, orderID).State == "quotation_approved" && e != nil && e.Status == "applied"
	})
	if r := f.AuthedJSON(t, http.MethodPost, retry, tok, nil); r.Status != http.StatusConflict || hosttest.ErrorCode(t, r.Body) != "not_pending" {
		t.Fatalf("retry the cancel the order answered: %d %s, want 409 not_pending", r.Status, r.Body)
	}
}

// AC3b part 3: dismissing a failed order step, through the real path. A token receipt is cancelled with "back to quotation"
// while the order's events are paused; the order is cancelled meanwhile, so when the events run the order refuses the step
// (order_moved_on): the receipt reads its step failed and the order lists it. Dismissed with a reason, the order stops listing
// it and the receipt's history still shows the failed step and who dismissed it and why. The same command id again is the
// first answer replayed and writes nothing; another id finds nothing left to dismiss (409 not_pending).
func TestHTTP_OrdersDismissesAFailedOrderStep(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewHTTPChainFixture(t, nil) // the public chain: the command id is replayed there
	tok := f.RegisterAndLogin(t, "rctdismiss").AccessToken
	events := hosttest.StartOrderEventStack(t, f.Pool)
	orderPath := hosttest.OrdersApprovedOrder(t, f, tok)
	orderID := orderPath[len("/api/v1/orders/orders/"):]
	token := hosttest.PayToken(t, f, tok, orderID, 25_000)

	events.Pause()
	if r := f.AuthedJSON(t, http.MethodPost, hosttest.ReceiptsPath+"/"+token+"/cancellations", tok,
		ordersports.CancelReceiptRequest{Reason: "entered twice", Order: "back_to_quotation"}); r.Status != http.StatusOK {
		t.Fatalf("cancel the receipt: %d %s", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPost, orderPath+"/cancel", tok, ordersports.CancelOrderRequest{Reason: "customer withdrew", Money: "keep_as_advance"}); r.Status != http.StatusOK {
		t.Fatalf("cancel the order meanwhile: %d %s", r.Status, r.Body)
	}
	events.Resume()
	hosttest.WaitFor(t, "the order refuses the step", func() bool {
		e := readReceipt(t, f, tok, token).OrderEffect
		return e != nil && e.Status == "failed"
	})
	if got := readReceipt(t, f, tok, token).OrderEffect; got.Reason != "order_moved_on" || got.Dismissal != nil {
		t.Fatalf("the failed step: %+v, want order_moved_on, not dismissed", got)
	}
	if got := hosttest.ReadOrder(t, f, tok, orderID).ReceiptEffects; len(got) != 1 || got[0].ReceiptID != token {
		t.Fatalf("the order lists the failed step: %+v, want the one of %s", got, token)
	}

	dismiss := hosttest.ReceiptsPath + "/" + token + "/effect-dismissals"
	commandID := uuid.NewString()
	send := func(id string) hosttest.HttpResp {
		return f.DoWithHeaders(t, http.MethodPost, dismiss, tok, ordersports.DismissOrderEffectRequest{Reason: "The order was cancelled by hand."},
			map[string]string{"X-Command-Id": id})
	}
	first := send(commandID)
	var dto ordersports.ReceiptDto
	if first.Status != http.StatusOK || json.Unmarshal(first.Body, &dto) != nil || dto.OrderEffect == nil || dto.OrderEffect.Dismissal == nil {
		t.Fatalf("dismiss: %d %s, want 200 with the dismissal", first.Status, first.Body)
	}
	if d := dto.OrderEffect.Dismissal; d.Reason != "The order was cancelled by hand." || d.DismissedByMembership == "" || d.DismissedBySupport {
		t.Fatalf("the dismissal: %+v, want the reason and the member who dismissed it", d)
	}
	if got := hosttest.ReadOrder(t, f, tok, orderID).ReceiptEffects; len(got) != 0 {
		t.Fatalf("the order after the dismissal still lists %+v", got)
	}
	if got := readReceipt(t, f, tok, token).OrderEffect; got == nil || got.Status != "failed" || got.Dismissal == nil || got.Dismissal.DismissedAt != dto.OrderEffect.Dismissal.DismissedAt {
		t.Fatalf("the receipt's history after the dismissal: %+v, want the failed step with its dismissal", got)
	}

	again := send(commandID)
	if again.Status != http.StatusOK || again.Header.Get("X-Idempotent-Replay") != "true" || string(again.Body) != string(first.Body) {
		t.Fatalf("the same command id again: %d replay=%q, want the first answer replayed", again.Status, again.Header.Get("X-Idempotent-Replay"))
	}
	var dismissed bool
	if err := pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), tenancy.ID(hosttest.TenantOfToken(t, tok)), func(ctx context.Context, tx pgx.Tx) (err error) {
		dismissed, err = orderstest.ReceiptEffectDismissed(ctx, tx, tenancy.ID(hosttest.TenantOfToken(t, tok)), token)
		return err
	}); err != nil || !dismissed {
		t.Fatalf("dismissal written for the receipt: %v (%v), want one", dismissed, err)
	}
	if r := send(uuid.NewString()); r.Status != http.StatusConflict || hosttest.ErrorCode(t, r.Body) != "not_pending" {
		t.Fatalf("dismiss again under another command id: %d %s, want 409 not_pending", r.Status, r.Body)
	}
}

// AC3b part 3: the receipts list on the list framework (ADR 0089), over HTTP: the sort the caller asked for and answered,
// the status / method / date filters, a text search over the number and the reference, a cursor that keeps its sort, and
// the refusals (a sort the list does not have, a cursor of another sort, a status it has not, a text too short).
func TestHTTP_OrdersReceiptsListSortFilterSearchAndCursor(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	tok := f.RegisterAndLogin(t, "rctlist").AccessToken
	lead := f.LeadFor(t, tok)
	day := func(back int) string { return time.Now().AddDate(0, 0, -back).Format(time.DateOnly) }
	rec := func(amount int64, method, ref string, back int) string {
		return hosttest.RecordReceipt(t, f, tok, ordersports.RecordReceiptRequest{CustomerLeadID: lead, AmountPaise: amount, Method: method, Reference: ref, ReceivedOn: day(back)})
	}
	a := rec(30_000, "upi", "UTR-ALPHA", 3)
	b := rec(10_000, "cash", "", 2)
	c := rec(20_000, "upi", "UTR-BRAVO", 1)
	if r := f.AuthedJSON(t, http.MethodPost, hosttest.ReceiptsPath+"/"+b+"/cancellations", tok, ordersports.CancelReceiptRequest{Reason: "keyed twice"}); r.Status != http.StatusOK {
		t.Fatalf("cancel the cash receipt: %d %s", r.Status, r.Body)
	}
	list := func(query string) ordersports.ListReceiptsResponse {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodGet, hosttest.ReceiptsPath+query, tok, nil)
		var out ordersports.ListReceiptsResponse
		if r.Status != http.StatusOK || json.Unmarshal(r.Body, &out) != nil {
			t.Fatalf("list receipts %q: %d %s", query, r.Status, r.Body)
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
		r := f.AuthedJSON(t, http.MethodGet, hosttest.ReceiptsPath+tc.query, tok, nil)
		if r.Status != http.StatusBadRequest || hosttest.ErrorCode(t, r.Body) != tc.code {
			t.Errorf("list receipts %q: %d %s, want 400 %s", tc.query, r.Status, r.Body, tc.code)
		}
	}
}

// AC3b part 3 item 5: an order refund may name the day it was paid (paid_on) over HTTP. The day is answered as the payment's
// received_at; one after the business day is 422 paid_on date_in_future; one before the money came in is 422 paid_on
// before_money; paid_on beside received_at, and a day that is no date, are refused.
func TestHTTP_OrdersRefundNamesTheDayItWasPaid(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	hosttest.StartFulfilmentStack(t, f.Pool)
	tok := f.RegisterAndLogin(t, "refundday").AccessToken
	lead := f.LeadFor(t, tok)
	_, orderID := f.QuoteAndOrder(t, tok, lead)
	orderPath := "/api/v1/orders/orders/" + orderID
	hosttest.ClearedChequeOn(t, f, tok, lead, orderID, 25_000) // money paid on the order that a refund may pay back
	today, err := time.Parse(time.DateOnly, hosttest.BusinessToday())
	if err != nil {
		t.Fatalf("business today: %v", err)
	}
	refund := func(req ordersports.RecordPaymentRequest) hosttest.HttpResp {
		req.Kind, req.Method, req.AmountPaise = "refund", "upi", 1_000
		return f.AuthedJSON(t, http.MethodPost, orderPath+"/payments", tok, req)
	}
	expect := func(what string, r hosttest.HttpResp, status int, code string) {
		t.Helper()
		if r.Status != status || (code != "" && !strings.Contains(string(r.Body), code)) {
			t.Errorf("%s: %d %s, want %d %s", what, r.Status, r.Body, status, code)
		}
	}
	expect("a day after the business day", refund(ordersports.RecordPaymentRequest{PaidOn: today.AddDate(0, 0, 1).Format(time.DateOnly)}), http.StatusUnprocessableEntity, "date_in_future")
	expect("a day before the money came in", refund(ordersports.RecordPaymentRequest{PaidOn: today.AddDate(0, 0, -3).Format(time.DateOnly)}), http.StatusUnprocessableEntity, "before_money")
	expect("a day that is no date", refund(ordersports.RecordPaymentRequest{PaidOn: "yesterday"}), http.StatusBadRequest, "invalid_date")
	expect("today", refund(ordersports.RecordPaymentRequest{PaidOn: today.Format(time.DateOnly)}), http.StatusCreated, "")

	r := f.AuthedJSON(t, http.MethodGet, orderPath+"/payments", tok, nil)
	var list ordersports.ListPaymentsResponse
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &list) != nil {
		t.Fatalf("list the order's payments: %d %s", r.Status, r.Body)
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
		t.Errorf("the refund is not on the order's payments: %s", r.Body)
	}
}

// AC3b fix wave I1: "Try again" of a cancellation restarts the stall clock the order read shows. A cancel whose settlement has
// not run reads stalled once it waited past the saga's stall time; the retry asks again and the order then reads not stalled
// (so the person sees the retry did something), until it has waited that long again.
func TestHTTP_OrdersTryAgainOfACancellationRestartsItsStallClock(t *testing.T) {
	t.Parallel()
	var skew atomic.Int64
	f := hosttest.NewHTTPFixtureClocks(t, time.Now, func() time.Time { return time.Now().Add(time.Duration(skew.Load())) }, false, 0, 0, nil)
	tok := f.RegisterAndLogin(t, "cancelclock").AccessToken
	events := hosttest.StartOrderEventStack(t, f.Pool)
	orderPath := hosttest.OrdersApprovedOrder(t, f, tok)
	orderID := orderPath[len("/api/v1/orders/orders/"):]
	hosttest.PayToken(t, f, tok, orderID, 25_000)

	events.Pause()
	if r := f.AuthedJSON(t, http.MethodPost, orderPath+"/cancel", tok, ordersports.CancelOrderRequest{Reason: "customer withdrew", Money: "keep_as_advance"}); r.Status != http.StatusOK {
		t.Fatalf("cancel the order: %d %s", r.Status, r.Body)
	}
	if c := hosttest.ReadOrder(t, f, tok, orderID).Cancellation; c == nil || c.Settlement != "pending" || c.Stalled {
		t.Fatalf("a fresh cancel: %+v, want pending, not stalled", c)
	}
	skew.Store(int64(messaging.SagaStallAfter + time.Minute))
	if c := hosttest.ReadOrder(t, f, tok, orderID).Cancellation; c == nil || !c.Stalled {
		t.Fatalf("a cancel unanswered past the stall time: %+v, want stalled", c)
	}

	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/orders/"+orderID+"/cancellations/retry", tok, nil)
	var again ordersports.OrderDto
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &again) != nil || again.Cancellation == nil || again.Cancellation.Stalled {
		t.Fatalf("the retry's answer: %d %s, want 200 pending and not stalled", r.Status, r.Body)
	}
	if c := hosttest.ReadOrder(t, f, tok, orderID).Cancellation; c == nil || c.Settlement != "pending" || c.Stalled {
		t.Fatalf("the order read after the retry: %+v, want pending, not stalled", c)
	}
	skew.Add(int64(messaging.SagaStallAfter + time.Minute))
	if c := hosttest.ReadOrder(t, f, tok, orderID).Cancellation; c == nil || !c.Stalled {
		t.Fatalf("the retry unanswered past the stall time again: %+v, want stalled", c)
	}
	events.Resume()
}

// AC3b fix wave I2 and wave 2 (F2): every state the reads call stalled has a way out. The states are the ones
// [ordersports.StalledStates] lists, each with a scenario below (the test fails when one has none, or one is no state):
// the order is left waiting, the clock moves past the stall time, each reads stalled, its Try again is the state's route
// and answers 200 (never not_pending), and the read then says it is waiting afresh. The stock release waits because this
// stack leaves out Inventory's answer ([inventorysubscribers.HandlerReleaseOnOrderReopened]).
func TestHTTP_OrdersEveryStalledStateHasATryAgain(t *testing.T) {
	t.Parallel()
	var skew atomic.Int64
	f := hosttest.NewHTTPFixtureClocks(t, time.Now, func() time.Time { return time.Now().Add(time.Duration(skew.Load())) }, false, 0, 0, nil)
	tok := f.RegisterAndLogin(t, "everystall").AccessToken
	events := hosttest.StartOrderEventStackKeeping(t, f.Pool, func(h string) bool {
		return hosttest.OrderEventStackHandler(h) && h != inventorysubscribers.HandlerReleaseOnOrderReopened
	})
	idOf := func(orderPath string) string { return strings.TrimPrefix(orderPath, "/api/v1/orders/orders/") }

	stalledReceipt := func(id string) bool {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodGet, hosttest.ReceiptsPath+"?page_size=100", tok, nil)
		var out ordersports.ListReceiptsResponse
		if r.Status != http.StatusOK || json.Unmarshal(r.Body, &out) != nil {
			t.Fatalf("list receipts: %d %s", r.Status, r.Body)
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
			pendingOrder := hosttest.OrdersApprovedOrder(t, f, tok)
			o := hosttest.ReadOrder(t, f, tok, idOf(pendingOrder))
			pending := hosttest.RecordReceipt(t, f, tok, ordersports.RecordReceiptRequest{CustomerLeadID: o.CustomerLeadID, AmountPaise: 25_000, Method: "upi",
				Reference: "UTR-" + uuid.NewString(), ReceivedOn: o.CreatedAt.UTC().Format(time.DateOnly), OrderID: idOf(pendingOrder)})
			return scenario{hosttest.ReceiptsPath + "/" + pending + "/retry", func() bool { return stalledReceipt(pending) }}
		}},
		"token_held": {
			running: func() { heldOrder = hosttest.OrdersConfirmedOrder(t, f, tok) },
			paused: func() scenario {
				if r := f.AuthedJSON(t, http.MethodPost, heldOrder+"/pack", tok, ordersports.PackOrderRequest{CarrierName: "BlueDart", BoxCount: 1, WeightGrams: 100}); r.Status != http.StatusOK {
					t.Fatalf("pack: %d %s", r.Status, r.Body)
				}
				if r := f.AuthedJSON(t, http.MethodPost, heldOrder+"/invoice", tok, nil); r.Status != http.StatusOK {
					t.Fatalf("invoice: %d %s", r.Status, r.Body)
				}
				held := hosttest.ReadOrder(t, f, tok, idOf(heldOrder)).Token.ReceiptID
				return scenario{hosttest.ReceiptsPath + "/" + held + "/retry", func() bool { return stalledReceipt(held) }}
			},
		},
		"receipt_cancel": {
			running: func() {
				receiptCancelled = hosttest.PayToken(t, f, tok, idOf(hosttest.OrdersApprovedOrder(t, f, tok)), 25_000)
			},
			paused: func() scenario {
				if r := f.AuthedJSON(t, http.MethodPost, hosttest.ReceiptsPath+"/"+receiptCancelled+"/cancellations", tok,
					ordersports.CancelReceiptRequest{Reason: "entered twice", Order: "back_to_quotation"}); r.Status != http.StatusOK {
					t.Fatalf("cancel the receipt: %d %s", r.Status, r.Body)
				}
				return scenario{hosttest.ReceiptsPath + "/" + receiptCancelled + "/cancellations/retry", func() bool { return stalledReceipt(receiptCancelled) }}
			},
		},
		"cancel_settlement": {paused: func() scenario {
			cancelled := hosttest.OrdersApprovedOrder(t, f, tok)
			if r := f.AuthedJSON(t, http.MethodPost, cancelled+"/cancel", tok, ordersports.CancelOrderRequest{Reason: "customer withdrew"}); r.Status != http.StatusOK {
				t.Fatalf("cancel the order: %d %s", r.Status, r.Body)
			}
			return scenario{cancelled + "/cancellations/retry", func() bool {
				c := hosttest.ReadOrder(t, f, tok, idOf(cancelled)).Cancellation
				return c != nil && c.Stalled
			}}
		}},
		"stock_release": {
			running: func() {
				stockOrder = hosttest.OrdersConfirmedOrder(t, f, tok)
				receipt := hosttest.ReadOrder(t, f, tok, idOf(stockOrder)).Token.ReceiptID
				if r := f.AuthedJSON(t, http.MethodPost, hosttest.ReceiptsPath+"/"+receipt+"/cancellations", tok,
					ordersports.CancelReceiptRequest{Reason: "the cheque came back", Order: "back_to_quotation"}); r.Status != http.StatusOK {
					t.Fatalf("cancel the token receipt: %d %s", r.Status, r.Body)
				}
				hosttest.WaitFor(t, "the order goes back to quotation and waits for its stock release", func() bool {
					o := hosttest.ReadOrder(t, f, tok, idOf(stockOrder))
					return o.State == "quotation_approved" && o.StockRelease != nil
				})
			},
			paused: func() scenario {
				return scenario{stockOrder + "/stock-releases/retry", func() bool {
					s := hosttest.ReadOrder(t, f, tok, idOf(stockOrder)).StockRelease
					return s != nil && s.Stalled
				}}
			},
		},
		"stock_reservation": {paused: func() scenario {
			unansweredOrder = hosttest.OrdersApprovedOrder(t, f, tok)
			id := idOf(unansweredOrder)
			if r := f.AuthedJSON(t, http.MethodPost, unansweredOrder+"/confirm", tok, nil); r.Status != http.StatusOK {
				t.Fatalf("confirm: %d %s", r.Status, r.Body)
			}
			return scenario{unansweredOrder + "/stock-reservations", func() bool {
				s := hosttest.ReadOrder(t, f, tok, id).Stock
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
	events.Pause()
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
		if r := f.AuthedJSON(t, http.MethodPost, sc.route, tok, nil); r.Status != http.StatusOK {
			t.Errorf("%s: Try again %s answered %d %s, want 200", name, sc.route, r.Status, r.Body)
		}
		if sc.stalled() {
			t.Errorf("%s: still stalled after Try again", name)
		}
	}
	events.Resume()
}
