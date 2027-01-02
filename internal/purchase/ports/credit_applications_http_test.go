package ports_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/app"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command/commandtest"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill/billtest"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication/creditapplicationtest"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote/debitnotetest"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable/openingpayabletest"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment/paymenttest"
	"github.com/leadkart/leadkart-go/internal/purchase/ports"
)

// The company and the member of permVerifier's token.
const (
	creditTenant = tenancy.ID("0193a1b2-0000-7000-8000-0000000000aa")
	creditMember = memberid.ID("0193a1b2-0000-7000-8000-0000000000dd")
)

// The business day of the credit routes' clock, and the documents' dates before it.
var (
	creditNow    = time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	creditPaidOn = time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	creditBilled = time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
)

// supplierNames names the suppliers of the reads.
type supplierNames map[string]string

func (n supplierNames) SupplierNames(_ context.Context, _ tenancy.ID, ids []string) (map[string]string, error) {
	out := make(map[string]string, len(ids))
	for _, id := range ids {
		out[id] = n[id]
	}
	return out, nil
}

// creditRig is Purchase's credit routes over fakes, served to a member holding perms.
type creditRig struct {
	mux      *http.ServeMux
	payments *paymenttest.FakeRepository
	bills    *billtest.FakeRepository
	openings *openingpayabletest.FakeRepository
	notes    *debitnotetest.FakeRepository
	apps     *creditapplicationtest.FakeRepository
	supplier string
}

func newCreditRig(t *testing.T, perms ...string) *creditRig {
	t.Helper()
	r := &creditRig{payments: paymenttest.NewFakeRepository(), bills: billtest.NewFakeRepository(),
		openings: openingpayabletest.NewFakeRepository(), notes: debitnotetest.NewFakeRepository(),
		apps: creditapplicationtest.NewFakeRepository(), supplier: uuid.NewString()}
	openings, notes := r.openings, r.notes
	clock := func() time.Time { return creditNow }
	newAppID := func() creditapplication.ID { return creditapplication.ID(uuid.NewString()) }
	names := supplierNames{r.supplier: "Sun Remedies"}
	a := app.Application{Now: clock,
		Commands: app.Commands{
			ApplyCredit:              command.NewApplyCreditHandler(passThrough{}, passThrough{}, commandtest.FakeTargetParties{Bills: r.bills, Openings: openings}, r.apps, r.payments, r.bills, openings, notes, clock, newAppID),
			ReverseCreditApplication: command.NewReverseCreditApplicationHandler(passThrough{}, passThrough{}, r.apps, r.payments, r.bills, openings, notes, clock, newAppID),
			CancelPayment:            command.NewCancelPaymentHandler(passThrough{}, passThrough{}, r.apps, r.payments, r.bills, openings, clock, newAppID),
		},
		Queries: app.Queries{
			GetPayment:        query.NewGetPaymentHandler(r.payments, names),
			GetOpeningPayable: query.NewGetOpeningPayableHandler(openings, names),
			GetDebitNote:      query.NewGetDebitNoteHandler(notes, names),
		},
	}
	a.Commands.CancelOpeningPayable = command.NewCancelOpeningPayableHandler(passThrough{}, passThrough{}, openings, clock)
	a.Commands.CancelDebitNote = command.NewCancelDebitNoteHandler(passThrough{}, passThrough{}, notes, r.bills, clock)
	r.mux = http.NewServeMux()
	ports.AddRoutes(r.mux, slog.New(slog.NewTextHandler(io.Discard, nil)), a, permVerifier{perms: perms}, stubStampValidator{}, testExporter(), noAsks{})
	return r
}

// advance stands a payment of the supplier, paid on creditPaidOn, all of it on account.
func (r *creditRig) advance(t *testing.T, amount int64) payment.ID {
	t.Helper()
	p, err := payment.New(payment.NewInput{ID: payment.ID(uuid.NewString()), TenantID: creditTenant, NumberSeq: 7, Actor: creditMember,
		SupplierID: r.supplier, AmountPaise: amount, Method: payment.MethodNEFT, Reference: "UTR7", PaidOn: creditPaidOn, Now: creditNow})
	require.NoError(t, err)
	require.NoError(t, r.payments.Add(t.Context(), p))
	return p.ID()
}

// openBill stands a bill of the supplier dated creditBilled, owing outstanding.
func (r *creditRig) openBill(outstanding int64) bill.ID {
	id := bill.ID(uuid.NewString())
	r.bills.Bills[id] = bill.UnmarshalFromDB(bill.Snapshot{ID: id, TenantID: creditTenant, NumberSeq: 1, SupplierID: r.supplier,
		InvoiceNo: "INV/" + id.String()[28:], BillDate: creditBilled, DueOn: creditBilled.AddDate(0, 0, 30), Review: bill.ReviewOK,
		Taxable: outstanding, Outstanding: outstanding, CreatedAt: creditNow, UpdatedAt: creditNow, CreatedBy: creditMember})
	return id
}

func (r *creditRig) send(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		require.NoError(t, err)
		buf = strings.NewReader(string(raw))
	}
	req := httptest.NewRequestWithContext(t.Context(), method, path, buf)
	req.Header.Set("Authorization", "Bearer t")
	rec := httptest.NewRecorder()
	r.mux.ServeHTTP(rec, req)
	return rec
}

// refusal is a problem body's code and its per-field errors.
type refusal struct {
	Error  string              `json:"error"`
	Errors map[string][]string `json:"errors"`
}

func refusalOf(t *testing.T, rec *httptest.ResponseRecorder) refusal {
	t.Helper()
	var got refusal
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got), rec.Body.String())
	return got
}

func toBillLine(id bill.ID, amount int64) ports.ApplicationLineDto {
	return ports.ApplicationLineDto{TargetKind: "bill", TargetID: id.String(), AmountPaise: amount}
}

// The three credit writes take purchase.payments.record: a member who may only read payments is refused all three.
func TestPurchaseHTTP_CreditRoutesNeedPaymentsRecord(t *testing.T) {
	t.Parallel()
	id := uuid.NewString()
	for _, route := range []string{
		"/api/v1/purchase/credit-applications",
		"/api/v1/purchase/credit-applications/" + id + "/reversals",
		"/api/v1/purchase/payments/" + id + "/cancellations",
	} {
		r := newCreditRig(t, permission.IdentityPermissions.Purchase.Payments.Read)
		rec := r.send(t, http.MethodPost, route, map[string]any{})
		require.Equal(t, http.StatusForbidden, rec.Code, "%s: %s", route, rec.Body.String())
	}
}

// A refusal of one application line answers the line's own code and names the line by its index in the request:
// errors["applications[1].amount_paise"]. The wrapped bill sentinel must not answer first without the field.
func TestPurchaseHTTP_LineRefusalNamesTheLine(t *testing.T) {
	t.Parallel()
	pu := permission.IdentityPermissions.Purchase
	r := newCreditRig(t, pu.Payments.Record, pu.Payments.Read)
	p := r.advance(t, 10000)
	b1, b2 := r.openBill(3000), r.openBill(2000)

	rec := r.send(t, http.MethodPost, "/api/v1/purchase/credit-applications", ports.CreditApplicationRequest{PartyID: r.supplier,
		SourceKind: "payment", SourceID: p.String(), Applications: []ports.ApplicationLineDto{toBillLine(b1, 3000), toBillLine(b2, 2001)}})

	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	got := refusalOf(t, rec)
	require.Equal(t, settlement.CodeExceedsOutstanding, got.Error)
	require.Equal(t, map[string][]string{"applications[1].amount_paise": {settlement.CodeExceedsOutstanding}}, got.Errors)
	require.Zero(t, r.apps.Batches, "a refused apply writes no application")
}

// Applying credit answers 200 with the source exactly as its GET answers it, and 204 to a writer who may not read
// payments (ADR 0074); a reversal answers the source the same way.
func TestPurchaseHTTP_ApplyAnswersTheSourceAsItsGet(t *testing.T) {
	t.Parallel()
	pu := permission.IdentityPermissions.Purchase
	r := newCreditRig(t, pu.Payments.Record, pu.Payments.Read)
	p := r.advance(t, 10000)
	b := r.openBill(6000)

	rec := r.send(t, http.MethodPost, "/api/v1/purchase/credit-applications", ports.CreditApplicationRequest{PartyID: r.supplier,
		SourceKind: "payment", SourceID: p.String(), Applications: []ports.ApplicationLineDto{toBillLine(b, 4000)}})

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	get := r.send(t, http.MethodGet, "/api/v1/purchase/payments/"+p.String(), nil)
	require.Equal(t, http.StatusOK, get.Code, get.Body.String())
	require.JSONEq(t, get.Body.String(), rec.Body.String())
	require.Equal(t, get.Body.String(), rec.Body.String(), "the answer is the GET's bytes")
	var dto ports.PaymentDto
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &dto))
	require.EqualValues(t, 6000, dto.OnAccountPaise)
	require.EqualValues(t, 4000, dto.AppliedPaise, "applied = amount - on account")
	require.Nil(t, dto.CancelledAt)

	// the reversal of that application answers the source again, its money back on account
	var applied creditapplication.ID
	for id := range r.apps.Rows {
		applied = id
	}
	rev := r.send(t, http.MethodPost, "/api/v1/purchase/credit-applications/"+applied.String()+"/reversals", ports.ReasonRequest{Reason: "wrong bill"})
	require.Equal(t, http.StatusOK, rev.Code, rev.Body.String())
	get = r.send(t, http.MethodGet, "/api/v1/purchase/payments/"+p.String(), nil)
	require.Equal(t, get.Body.String(), rev.Body.String())
	require.NoError(t, json.Unmarshal(rev.Body.Bytes(), &dto))
	require.EqualValues(t, 10000, dto.OnAccountPaise)

	// a writer who may not read payments: 204, and the write commits
	w := newCreditRig(t, pu.Payments.Record)
	wp := w.advance(t, 5000)
	wb := w.openBill(5000)
	rec = w.send(t, http.MethodPost, "/api/v1/purchase/credit-applications", ports.CreditApplicationRequest{PartyID: w.supplier,
		SourceKind: "payment", SourceID: wp.String(), Applications: []ports.ApplicationLineDto{toBillLine(wb, 5000)}})
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	require.Empty(t, rec.Body.String())
	require.Zero(t, w.payments.Payments[wp].OnAccountPaise())
}

// applied_on after the business day is 422 date_in_future (the port's own check against the business day of
// the clock, never ?as_of=); nothing is written.
func TestPurchaseHTTP_ApplyRefusesAFutureDay(t *testing.T) {
	t.Parallel()
	pu := permission.IdentityPermissions.Purchase
	r := newCreditRig(t, pu.Payments.Record, pu.Payments.Read)
	p := r.advance(t, 10000)
	b := r.openBill(6000)

	rec := r.send(t, http.MethodPost, "/api/v1/purchase/credit-applications?as_of=2026-12-31", ports.CreditApplicationRequest{PartyID: r.supplier,
		SourceKind: "payment", SourceID: p.String(), AppliedOn: "2026-12-01", Applications: []ports.ApplicationLineDto{toBillLine(b, 4000)}})

	require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
	require.Equal(t, "date_in_future", refusalOf(t, rec).Error)
	require.Zero(t, r.apps.Batches)
}

// Cancelling a payment answers 200 the payment as its GET: cancelled, with its reason; a second cancel is 409
// already_cancelled.
func TestPurchaseHTTP_CancelAnswersThePayment(t *testing.T) {
	t.Parallel()
	pu := permission.IdentityPermissions.Purchase
	r := newCreditRig(t, pu.Payments.Record, pu.Payments.Read)
	p := r.advance(t, 10000)
	path := "/api/v1/purchase/payments/" + p.String() + "/cancellations"

	rec := r.send(t, http.MethodPost, path, ports.ReasonRequest{Reason: "entered twice"})

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	get := r.send(t, http.MethodGet, "/api/v1/purchase/payments/"+p.String(), nil)
	require.Equal(t, get.Body.String(), rec.Body.String())
	var dto ports.PaymentDto
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &dto))
	require.NotNil(t, dto.CancelledAt)
	require.Equal(t, "entered twice", dto.CancelReason)
	require.Equal(t, creditMember, r.payments.Payments[p].CancelledBy().MembershipID, "the member cancels")

	again := r.send(t, http.MethodPost, path, ports.ReasonRequest{Reason: "entered twice"})
	require.Equal(t, http.StatusConflict, again.Code, again.Body.String())
	require.Equal(t, settlement.CodeAlreadyCancelled, refusalOf(t, again).Error)
}

// openingCredit stands an on-account payment of the old books of the supplier, a credit of amount.
func (r *creditRig) openingCredit(t *testing.T, amount int64) openingpayable.ID {
	t.Helper()
	o, err := openingpayable.New(openingpayable.NewInput{ID: openingpayable.ID(uuid.NewString()), TenantID: creditTenant, SupplierID: r.supplier,
		Kind: openingpayable.KindOnAccount, Number: "ADV-1", BillDate: creditBilled, OpenPaise: -amount, ImportID: uuid.NewString(),
		Actor: creditMember, Now: creditNow})
	require.NoError(t, err)
	require.NoError(t, r.openings.AddMany(t.Context(), creditTenant, []*openingpayable.OpeningPayable{o}))
	return o.ID()
}

// shortNote issues at once a short-supply debit note of the supplier for amount that names no bill: credit to apply.
func (r *creditRig) shortNote(t *testing.T, amount int64) debitnote.ID {
	t.Helper()
	d, err := debitnote.New(debitnote.NewInput{ID: debitnote.ID(uuid.NewString()), TenantID: creditTenant, NumberSeq: 2, Actor: creditMember,
		SupplierID: r.supplier, Reason: debitnote.ReasonShort, Now: creditNow,
		Lines: []debitnote.LineInput{{Description: "short supply", Qty: 1, RatePaise: amount, GSTRateBps: 0}}})
	require.NoError(t, err)
	require.NoError(t, r.notes.Add(t.Context(), d))
	return d.ID()
}

// An opening credit and a bill-less debit note answer exactly as their own GETs, each under its own read gate: a
// caller who reads payments but not bills gets 204 for a debit-note source.
func TestPurchaseHTTP_ApplyAnswersEverySourceAsItsGet(t *testing.T) {
	t.Parallel()
	pu := permission.IdentityPermissions.Purchase
	r := newCreditRig(t, pu.Payments.Record, pu.Payments.Read, pu.Bills.Read)
	b := r.openBill(9000)

	credit := r.openingCredit(t, 2000)
	rec := r.send(t, http.MethodPost, "/api/v1/purchase/credit-applications", ports.CreditApplicationRequest{PartyID: r.supplier,
		SourceKind: "opening", SourceID: credit.String(), Applications: []ports.ApplicationLineDto{toBillLine(b, 2000)}})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	get := r.send(t, http.MethodGet, "/api/v1/purchase/opening-payables/"+credit.String(), nil)
	require.Equal(t, http.StatusOK, get.Code, get.Body.String())
	require.Equal(t, get.Body.String(), rec.Body.String(), "the opening's answer is its GET's bytes")

	note := r.shortNote(t, 3000)
	rec = r.send(t, http.MethodPost, "/api/v1/purchase/credit-applications", ports.CreditApplicationRequest{PartyID: r.supplier,
		SourceKind: "debit_note", SourceID: note.String(), Applications: []ports.ApplicationLineDto{toBillLine(b, 3000)}})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	get = r.send(t, http.MethodGet, "/api/v1/purchase/debit-notes/"+note.String(), nil)
	require.Equal(t, http.StatusOK, get.Code, get.Body.String())
	require.Equal(t, get.Body.String(), rec.Body.String(), "the debit note's answer is its GET's bytes")

	// payments.read is not bills.read: the debit note is not this caller's to read
	w := newCreditRig(t, pu.Payments.Record, pu.Payments.Read)
	wb, wn := w.openBill(4000), w.shortNote(t, 1000)
	rec = w.send(t, http.MethodPost, "/api/v1/purchase/credit-applications", ports.CreditApplicationRequest{PartyID: w.supplier,
		SourceKind: "debit_note", SourceID: wn.String(), Applications: []ports.ApplicationLineDto{toBillLine(wb, 1000)}})
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	require.Empty(t, rec.Body.String())
	require.Zero(t, w.notes.Notes[wn].UnappliedPaise(), "the 204 apply committed")
}

// The ids of the body are canonical before any comparison: an upper-case party, source and target apply. A
// malformed one is 422 validation_failed naming its field, and nothing is written.
func TestPurchaseHTTP_ApplyBodyIDsAreCanonical(t *testing.T) {
	t.Parallel()
	pu := permission.IdentityPermissions.Purchase
	r := newCreditRig(t, pu.Payments.Record, pu.Payments.Read)
	p := r.advance(t, 5000)
	b := r.openBill(5000)

	rec := r.send(t, http.MethodPost, "/api/v1/purchase/credit-applications", ports.CreditApplicationRequest{PartyID: strings.ToUpper(r.supplier),
		SourceKind: "payment", SourceID: strings.ToUpper(p.String()),
		Applications: []ports.ApplicationLineDto{{TargetKind: "bill", TargetID: strings.ToUpper(b.String()), AmountPaise: 1000}}})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.EqualValues(t, 4000, r.bills.Bills[b].Outstanding())

	for field, req := range map[string]ports.CreditApplicationRequest{
		"party_id":  {PartyID: "nope", SourceKind: "payment", SourceID: p.String(), Applications: []ports.ApplicationLineDto{toBillLine(b, 1)}},
		"source_id": {PartyID: r.supplier, SourceKind: "payment", SourceID: "", Applications: []ports.ApplicationLineDto{toBillLine(b, 1)}},
		"applications[0].target_id": {PartyID: r.supplier, SourceKind: "payment", SourceID: p.String(),
			Applications: []ports.ApplicationLineDto{{TargetKind: "bill", TargetID: "b-1", AmountPaise: 1}}},
	} {
		got := r.send(t, http.MethodPost, "/api/v1/purchase/credit-applications", req)
		require.Equal(t, http.StatusUnprocessableEntity, got.Code, "%s: %s", field, got.Body.String())
		require.Equal(t, refusal{Error: "validation_failed", Errors: map[string][]string{field: {"invalid_id"}}}, refusalOf(t, got), field)
	}
	require.Equal(t, 1, r.apps.Batches, "only the upper-case apply wrote")
}
