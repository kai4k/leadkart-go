//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses context.WithTimeout(90s)
// internally; every request uses t.Context().
//
// arch-test:no-synctest — the proofs run the real routes against a real Postgres; virtual time cannot
// model that.
//

// Applying a supplier's credit end to end (apply-credit spec 2026-12-14): a payment's money on account, an imported
// opening credit and a debit note that names no bill are set against bills and opening bills; an application is
// undone by a reversal; a payment entered by mistake is cancelled; a retried write replays its first answer.

package ports_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/host"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	invports "github.com/leadkart/leadkart-go/internal/inventory/ports"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
	purchaseadapters "github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	purchaseports "github.com/leadkart/leadkart-go/internal/purchase/ports"
)

// A payment settles one bill at entry and leaves the rest on account; the money on account is applied to the
// next bill later, and that application undone: the bill owes again and the money is back on account.
func TestHTTP_PurchaseCreditApplications_PaymentOnAccountThenApplyThenUndo(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	_, bills := r.CreditBills(t, 20, 20) // 105000 each
	a, b := bills[0], bills[1]

	p := r.Pay(t, 150000, hosttest.ToBill(a, 105000))
	got := r.Get(t, "/payments/"+p)
	if hosttest.Num(got, "on_account_paise") != 45000 || hosttest.Num(got, "applied_paise") != 105000 || got["cancelled_at"] != nil || r.Owed(t, a) != 0 {
		t.Fatalf("payment at entry: %v, bill A owes %v", got, r.Owed(t, a))
	}

	// the money on account goes to bill B: the answer is the payment as its GET
	st, out := r.Post(t, "/credit-applications", r.ApplyFrom("payment", p, hosttest.ToBill(b, 45000)))
	if st != http.StatusOK || out["id"] != p || hosttest.Num(out, "on_account_paise") != 0 || hosttest.Num(out, "applied_paise") != 150000 {
		t.Fatalf("apply: %d %v, want 200 the payment with nothing on account", st, out)
	}
	payables, _ := r.Get(t, "/payables?supplier_id="+r.SupplierID)["items"].([]any)
	if len(payables) != 1 || payables[0].(map[string]any)["id"] != b || hosttest.Num(payables[0].(map[string]any), "outstanding_paise") != 60000 {
		t.Fatalf("payables after the apply: %v, want bill B owing 60000 alone", payables)
	}
	// attack: more than the payment holds now
	if st, out = r.Post(t, "/credit-applications", r.ApplyFrom("payment", p, hosttest.ToBill(b, 1))); st != http.StatusConflict || hosttest.CodeOf(out) != "exceeds_credit" {
		t.Fatalf("apply past the credit: %d %v, want 409 exceeds_credit", st, out)
	}

	// undo it: bill B owes in full again and the money is back on account
	app := r.LiveApplication(t, p, b)
	st, out = r.Post(t, "/credit-applications/"+app+"/reversals", purchaseports.ReasonRequest{Reason: "meant for the next bill"})
	if st != http.StatusOK || out["id"] != p || hosttest.Num(out, "on_account_paise") != 45000 {
		t.Fatalf("reverse: %d %v, want 200 the payment with 45000 on account", st, out)
	}
	if r.Owed(t, b) != 105000 {
		t.Fatalf("bill B owes %v after the undo, want 105000", r.Owed(t, b))
	}
	if sup := r.Get(t, "/suppliers/"+r.SupplierID); hosttest.Num(sup, "on_account_paise") != 45000 || hosttest.Num(sup, "outstanding_paise") != 105000 {
		t.Fatalf("supplier balance after the undo: %v", sup)
	}
	if apps, revs := r.CreditRows(t, p); apps != 2 || revs != 1 {
		t.Fatalf("rows of the payment: %d applications, %d reversals; want 2 and 1 (never deleted)", apps, revs)
	}
	// attack: the same application undone twice
	if st, out = r.Post(t, "/credit-applications/"+app+"/reversals", purchaseports.ReasonRequest{Reason: "again"}); st != http.StatusConflict ||
		hosttest.CodeOf(out) != "already_reversed" {
		t.Fatalf("second reversal: %d %v, want 409 already_reversed", st, out)
	}
	// an application dated after the business day is refused by the port
	future := r.ApplyFrom("payment", p, hosttest.ToBill(b, 100))
	future.AppliedOn = hosttest.PurchaseDay().AddDate(0, 0, 3).Format(time.DateOnly)
	if st, out = r.Post(t, "/credit-applications", future); st != http.StatusUnprocessableEntity || hosttest.CodeOf(out) != "date_in_future" {
		t.Fatalf("future applied_on: %d %v, want 422 date_in_future", st, out)
	}
}

// An opening credit imported from the old books and a debit note that names no bill both settle an opening bill;
// each answers its own GET.
func TestHTTP_PurchaseCreditApplications_ImportedOpeningCreditAndBilllessDebitNote(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	tid := tenancy.ID(r.Reg.TenantID)
	billed := hosttest.PurchaseDay().AddDate(0, -2, 0)
	opening := func(kind openingpayable.Kind, open int64, number string, terms int) string {
		o, err := openingpayable.New(openingpayable.NewInput{ID: openingpayable.ID(uuid.NewString()), TenantID: tid, SupplierID: r.SupplierID,
			Kind: kind, Number: number, BillDate: billed, TermsDays: terms, OpenPaise: open, ImportID: uuid.NewString(),
			Actor: memberid.ID(r.Reg.MembershipID), Now: time.Now().UTC()})
		if err != nil {
			t.Fatal(err)
		}
		if err := purchaseadapters.NewOpeningPayableRepository(r.F.Pool, pg.NewTransactor(r.F.Pool)).
			AddMany(t.Context(), tid, []*openingpayable.OpeningPayable{o}); err != nil {
			t.Fatalf("post the opening %s: %v", kind, err)
		}
		return o.ID().String()
	}
	oldBill := opening(openingpayable.KindBill, 100000, "OLD-1", 30)
	credit := opening(openingpayable.KindOnAccount, -20000, "ADV-1", 0) // an on-account payment has no terms
	toOpening := func(amount int64) purchaseports.ApplicationLineDto {
		return purchaseports.ApplicationLineDto{TargetKind: "opening", TargetID: oldBill, AmountPaise: amount}
	}

	// the opening credit: 200 the opening payable as its GET, no credit left
	st, out := r.Post(t, "/credit-applications", r.ApplyFrom("opening", credit, toOpening(20000)))
	if st != http.StatusOK || out["id"] != credit || hosttest.Num(out, "outstanding_paise") != 0 || hosttest.Num(out, "applied_paise") != 20000 {
		t.Fatalf("apply the opening credit: %d %v", st, out)
	}

	// a goods return that names no bill: 10 x 50.00 + 5% = 525.00 of credit once issued
	grn, _ := r.CreditBills(t)
	batchID, _, _ := r.BatchOf(t, grn)
	if mv := r.F.AuthedJSON(t, http.MethodPost, "/api/v1/inventory/batches/"+batchID+"/movements", r.Tok,
		invports.LogMovementRequest{Type: "quarantine", Quantity: 10, Reason: "expired in transit"}); mv.Status != http.StatusCreated {
		t.Fatalf("quarantine: %d %s", mv.Status, mv.Body)
	}
	st, out = r.Post(t, "/debit-notes", purchaseports.DebitNoteRequest{SupplierID: r.SupplierID, Reason: "expired",
		Lines: []purchaseports.DebitNoteLineRequest{{ProductID: r.ProductID, BatchID: batchID, Qty: 10}}})
	if st != http.StatusCreated {
		t.Fatalf("debit note: %d %v", st, out)
	}
	note, _ := out["id"].(string)
	if issued := r.WaitStatus(t, "/debit-notes/"+note, "issued"); hosttest.Num(issued, "unapplied_paise") != 52500 {
		t.Fatalf("an issued bill-less note: %v, want 52500 unapplied", issued)
	}
	st, out = r.Post(t, "/credit-applications", r.ApplyFrom("debit_note", note, toOpening(52500)))
	if st != http.StatusOK || out["id"] != note || hosttest.Num(out, "unapplied_paise") != 0 {
		t.Fatalf("apply the debit note: %d %v", st, out)
	}
	if got := r.Get(t, "/opening-payables/"+oldBill); hosttest.Num(got, "outstanding_paise") != 100000-20000-52500 {
		t.Fatalf("the opening bill: %v, want 27500 outstanding", got)
	}
	// attack: an opening bill that owes is no source
	owing := opening(openingpayable.KindBill, 5000, "OLD-2", 30)
	if st, out = r.Post(t, "/credit-applications", r.ApplyFrom("opening", owing, toOpening(1))); st != http.StatusConflict ||
		hosttest.CodeOf(out) != "source_not_credit" {
		t.Fatalf("an opening bill as a source: %d %v, want 409 source_not_credit", st, out)
	}
}

// Each credit write retried under its X-Command-Id answers its first answer again, marked a replay, and writes
// once: the apply, the reversal and the cancellation.
func TestHTTP_PurchaseCreditApplications_ReplayWritesOnce(t *testing.T) {
	t.Parallel()
	// served through main's public chain: the X-Command-Id replay is its idempotency middleware's
	f, _ := hosttest.NewHTTPChainFixtureOf(t, nil, func(pool *pgxpool.Pool, _ host.IdentityWiring) (crmapp.Application, ordersapp.Application, []host.ServerOption) {
		return crmapp.Application{}, host.WireOrders(hosttest.DepsOf(pool, nil)), []host.ServerOption{host.WithPurchase(host.WirePurchase(hosttest.DepsOf(pool, time.Now)))}
	})
	r := hosttest.PurchaseRigOn(t, f)
	_, bills := r.CreditBills(t, 20)
	p := r.Pay(t, 100000)
	twice := func(what, path string, body any) {
		t.Helper()
		cmd := map[string]string{"X-Command-Id": uuid.NewString()}
		first := r.F.DoWithHeaders(t, http.MethodPost, hosttest.PurchaseBase+path, r.Tok, body, cmd)
		r.F.WantStatus(t, what, first, http.StatusOK)
		if first.Header.Get("X-Idempotent-Replay") != "" {
			t.Fatalf("%s: the first answer is marked as a replay", what)
		}
		again := r.F.DoWithHeaders(t, http.MethodPost, hosttest.PurchaseBase+path, r.Tok, body, cmd)
		r.F.WantStatus(t, what+" retried", again, http.StatusOK)
		if again.Header.Get("X-Idempotent-Replay") != "true" || string(again.Body) != string(first.Body) {
			t.Fatalf("%s retried: replay=%q body %s, want the first answer replayed", what, again.Header.Get("X-Idempotent-Replay"), again.Body)
		}
	}

	twice("apply", "/credit-applications", r.ApplyFrom("payment", p, hosttest.ToBill(bills[0], 60000)))
	if apps, revs := r.CreditRows(t, p); apps != 1 || revs != 0 || r.Owed(t, bills[0]) != 45000 {
		t.Fatalf("after a retried apply: %d applications, %d reversals, bill owes %v; want 1, 0, 45000", apps, revs, r.Owed(t, bills[0]))
	}
	twice("reverse", "/credit-applications/"+r.LiveApplication(t, p, bills[0])+"/reversals", purchaseports.ReasonRequest{Reason: "wrong bill"})
	if apps, revs := r.CreditRows(t, p); apps != 1 || revs != 1 || r.Owed(t, bills[0]) != 105000 {
		t.Fatalf("after a retried reversal: %d applications, %d reversals, bill owes %v; want 1, 1, 105000", apps, revs, r.Owed(t, bills[0]))
	}
	twice("cancel", "/payments/"+p+"/cancellations", purchaseports.ReasonRequest{Reason: "entered twice"})
	if got := r.Get(t, "/payments/"+p); got["cancelled_at"] == nil || got["cancel_reason"] != "entered twice" {
		t.Fatalf("after a retried cancellation: %v", got)
	}
}

// Cancelling a payment reverses its live applications (one already undone stays as it is): its bills owe again,
// it keeps its number with cancelled_at and the reason, it leaves the supplier's money on account and is no source
// any more; a second cancel is 409 already_cancelled.
func TestHTTP_PurchasePaymentCancellation(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	_, bills := r.CreditBills(t, 20, 20)
	a, b := bills[0], bills[1]
	p := r.Pay(t, 150000, hosttest.ToBill(a, 105000))
	if st, out := r.Post(t, "/credit-applications", r.ApplyFrom("payment", p, hosttest.ToBill(b, 45000))); st != http.StatusOK {
		t.Fatalf("apply: %d %v", st, out)
	}
	if st, out := r.Post(t, "/credit-applications/"+r.LiveApplication(t, p, b)+"/reversals", purchaseports.ReasonRequest{Reason: "wrong bill"}); st != http.StatusOK {
		t.Fatalf("reverse: %d %v", st, out)
	}
	number, _ := r.Get(t, "/payments/"+p)["number"].(string)

	st, out := r.Post(t, "/payments/"+p+"/cancellations", purchaseports.ReasonRequest{Reason: "entered against the wrong supplier"})
	if st != http.StatusOK || out["id"] != p || out["number"] != number || out["cancelled_at"] == nil ||
		out["cancel_reason"] != "entered against the wrong supplier" || hosttest.Num(out, "applied_paise") != 0 {
		t.Fatalf("cancel: %d %v, want 200 the payment cancelled with its number", st, out)
	}
	if r.Owed(t, a) != 105000 || r.Owed(t, b) != 105000 {
		t.Fatalf("bills after the cancel: A owes %v, B %v; want both 105000", r.Owed(t, a), r.Owed(t, b))
	}
	if sup := r.Get(t, "/suppliers/"+r.SupplierID); hosttest.Num(sup, "on_account_paise") != 0 || hosttest.Num(sup, "outstanding_paise") != 210000 {
		t.Fatalf("supplier balance after the cancel: %v, want nothing on account and 210000 owed", sup)
	}
	if apps, revs := r.CreditRows(t, p); apps != 2 || revs != 2 {
		t.Fatalf("rows of the cancelled payment: %d applications, %d reversals; want 2 and 2 (only the live one reversed now)", apps, revs)
	}
	if st, out = r.Post(t, "/payments/"+p+"/cancellations", purchaseports.ReasonRequest{Reason: "again"}); st != http.StatusConflict ||
		hosttest.CodeOf(out) != "already_cancelled" {
		t.Fatalf("second cancel: %d %v, want 409 already_cancelled", st, out)
	}
	if st, out = r.Post(t, "/credit-applications", r.ApplyFrom("payment", p, hosttest.ToBill(a, 100))); st != http.StatusConflict || hosttest.CodeOf(out) != "source_not_credit" {
		t.Fatalf("a cancelled payment as a source: %d %v, want 409 source_not_credit", st, out)
	}
}

// A credit or money write's field refusal names its field on the wire, as orders' does: an empty reason, a line of
// nothing, a reason past its limit.
func TestHTTP_PurchaseMoneyFieldRefusalsNameTheirField(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	_, bills := r.CreditBills(t, 20, 20)
	p := r.Pay(t, 150000, hosttest.ToBill(bills[0], 50000))
	field := func(what string, st int, out map[string]any, key, code string) {
		t.Helper()
		errs, _ := out["errors"].(map[string]any)
		got, _ := errs[key].([]any)
		if st != http.StatusUnprocessableEntity || hosttest.CodeOf(out) != "validation_failed" || len(got) != 1 || got[0] != code {
			t.Fatalf("%s: %d %v, want 422 validation_failed errors.%s [%s]", what, st, out, key, code)
		}
	}
	st, out := r.Post(t, "/payments/"+p+"/cancellations", purchaseports.ReasonRequest{Reason: "  "})
	field("an empty cancel reason", st, out, "reason", "required")
	st, out = r.Post(t, "/credit-applications/"+r.LiveApplication(t, p, bills[0])+"/reversals", purchaseports.ReasonRequest{Reason: ""})
	field("an empty reversal reason", st, out, "reason", "required")
	st, out = r.Post(t, "/credit-applications", r.ApplyFrom("payment", p, hosttest.ToBill(bills[1], 0)))
	field("a line of nothing", st, out, "applications[0].amount_paise", "too_small")
	if st, out = r.Post(t, "/payments/"+p+"/cancellations", purchaseports.ReasonRequest{Reason: strings.Repeat("x", 501)}); st != http.StatusUnprocessableEntity ||
		hosttest.CodeOf(out) != "reason_too_long" {
		t.Fatalf("a cancel reason past its limit: %d %v, want 422 reason_too_long", st, out)
	}
}

// A text past its limit inside an indexed line names the line's field, the code the stable too_long (an error code
// never carries an index); a top-level text keeps its own <field>_too_long.
func TestHTTP_PurchaseDebitNoteLineTextNamesItsField(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	_, billID := r.BilledBatch(t)
	st, out := r.Post(t, "/debit-notes", purchaseports.DebitNoteRequest{SupplierID: r.SupplierID, BillID: billID, Reason: "short",
		Lines: []purchaseports.DebitNoteLineRequest{{Description: strings.Repeat("x", 201), BillLineNo: 1, Qty: 2}}})
	errs, _ := out["errors"].(map[string]any)
	if got, _ := errs["lines[0].description"].([]any); st != http.StatusUnprocessableEntity || hosttest.CodeOf(out) != "validation_failed" ||
		len(errs) != 1 || len(got) != 1 || got[0] != "too_long" {
		t.Fatalf("a line description past its limit: %d %v, want 422 validation_failed errors[lines[0].description] [too_long]", st, out)
	}
	st, out = r.Post(t, "/debit-notes", purchaseports.DebitNoteRequest{SupplierID: r.SupplierID, BillID: billID, Reason: "short",
		Lines: []purchaseports.DebitNoteLineRequest{{Description: "short supply", BillLineNo: 1, Qty: 2}}})
	if st != http.StatusCreated {
		t.Fatalf("short note: %d %v", st, out)
	}
	note, _ := out["id"].(string)
	if st, out = r.Post(t, "/debit-notes/"+note+"/credit-notes", purchaseports.CreditNoteRequest{SupplierCreditRef: strings.Repeat("x", 101)}); st != http.StatusUnprocessableEntity ||
		hosttest.CodeOf(out) != "supplier_credit_ref_too_long" {
		t.Fatalf("a credit-note ref past its limit: %d %v, want 422 supplier_credit_ref_too_long", st, out)
	}
}

// AC3b part 3: the supplier payments list on the list framework (ADR 0089), over HTTP: the sort asked for and answered, the
// status / method / date filters, a text search over the number, the reference and the supplier's name, a cursor that keeps
// its sort, and the refusals.
func TestHTTP_PurchasePaymentsListSortFilterSearchAndCursor(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	day := func(back int) string { return hosttest.PurchaseDay().AddDate(0, 0, -back).Format(time.DateOnly) }
	pay := func(amount int64, method, ref string, back int) string {
		st, out := r.Post(t, "/payments", purchaseports.PaymentRequest{SupplierID: r.SupplierID, AmountPaise: amount, Method: method, Reference: ref, PaidOn: day(back)})
		id, _ := out["id"].(string)
		if st != http.StatusCreated || id == "" {
			t.Fatalf("pay %d: %d %v", amount, st, out)
		}
		return id
	}
	a := pay(30_000, "neft", "UTR-ALPHA", 3)
	b := pay(10_000, "cash", "", 2)
	c := pay(20_000, "upi", "UTR-BRAVO", 1)
	if st, out := r.Post(t, "/payments/"+b+"/cancellations", purchaseports.ReasonRequest{Reason: "keyed twice"}); st != http.StatusOK {
		t.Fatalf("cancel the cash payment: %d %v", st, out)
	}
	list := func(q string) purchaseports.SortedListResponse[purchaseports.PaymentRowDto] {
		t.Helper()
		x := r.F.AuthedJSON(t, http.MethodGet, hosttest.PurchaseBase+"/payments"+q, r.Tok, nil)
		var out purchaseports.SortedListResponse[purchaseports.PaymentRowDto]
		if x.Status != http.StatusOK || json.Unmarshal(x.Body, &out) != nil {
			t.Fatalf("list payments %q: %d %s", q, x.Status, x.Body)
		}
		return out
	}
	ids := func(l purchaseports.SortedListResponse[purchaseports.PaymentRowDto]) []string {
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
		{"?status=unapplied&sort=date:asc", "date:asc", []string{a, c}},
		{"?method=neft&method=upi&sort=date:asc", "date:asc", []string{a, c}},
		{"?paid_from=" + day(2) + "&paid_to=" + day(1), "date:desc", []string{c, b}},
		{"?q=utr-bra", "date:desc", []string{c}},
		{"?q=sun", "date:desc", []string{c, b, a}}, // the supplier's name
		{"?q=zzz", "date:desc", []string{}},
	} {
		got := list(tc.query)
		if got.Sort != tc.sort || !slices.Equal(ids(got), tc.want) {
			t.Errorf("list payments %q: sort %q ids %v, want sort %q ids %v", tc.query, got.Sort, ids(got), tc.sort, tc.want)
		}
	}
	if number := r.Get(t, "/payments/"+a)["number"].(string); len(list("?q="+number).Items) != 1 {
		t.Errorf("list payments by its own number %s: want exactly one", number)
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
		{"?sort=supplier:asc", "invalid_sort"},
		{"?sort=date:desc&cursor=" + first.NextCursor, "invalid_cursor"},
		{"?status=paid", "invalid_filter"},
		{"?q=a", "search_query_too_short"},
	} {
		x := r.F.AuthedJSON(t, http.MethodGet, hosttest.PurchaseBase+"/payments"+tc.query, r.Tok, nil)
		if x.Status != http.StatusBadRequest || hosttest.ErrorCode(t, x.Body) != tc.code {
			t.Errorf("list payments %q: %d %s, want 400 %s", tc.query, x.Status, x.Body, tc.code)
		}
	}
}
