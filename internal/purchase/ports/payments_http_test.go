package ports

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/purchase/app"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command/commandtest"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill/billtest"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication/creditapplicationtest"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/docnumber"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable/openingpayabletest"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment/paymenttest"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier/suppliertest"
)

// inlineUoW runs fn directly: no real transaction (the integration tests prove atomicity).
type inlineUoW struct{}

func (inlineUoW) WithinTenantTx(ctx context.Context, _ string, fn func(context.Context) error) error {
	return fn(ctx)
}

// LockMoney is the supplier's money lock of a write with no real transaction: nothing to wait for.
func (inlineUoW) LockMoney(context.Context, tenant.ID, string) error { return nil }

// oneNumber allocates sequence 1 of every kind.
type oneNumber struct{}

func (oneNumber) Allocate(context.Context, tenant.ID, membership.ID, docnumber.Kind) (int64, error) {
	return 1, nil
}

// paymentRig is POST /payments over fakes: one supplier of the company, served to a member holding
// purchase.payments.record, on the business day of now.
type paymentRig struct {
	s        server
	ctx      context.Context
	now      time.Time
	tid      tenant.ID
	actor    membership.ID
	supplier string
	payments *paymenttest.FakeRepository
	bills    *billtest.FakeRepository
	openings *openingpayabletest.FakeRepository
	apps     *creditapplicationtest.FakeRepository
}

func newPaymentRig(t *testing.T) *paymentRig {
	t.Helper()
	return newPaymentRigAs(t, "")
}

// newPaymentRigAs is the rig served to LeadKart's operator person inside an impersonation session of the company
// (the token's membership is the session's, not a member's), or to the member when operator is empty.
func newPaymentRigAs(t *testing.T, operator string) *paymentRig {
	t.Helper()
	r := &paymentRig{now: time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC), tid: tenant.ID(uuid.NewString()), actor: membership.ID(uuid.NewString()),
		payments: paymenttest.NewFakeRepository(), bills: billtest.NewFakeRepository(), openings: openingpayabletest.NewFakeRepository(),
		apps: creditapplicationtest.NewFakeRepository()}
	clock := func() time.Time { return r.now }
	suppliers := suppliertest.NewFakeRepository()
	sup, err := command.NewCreateSupplierHandler(suppliers, clock, func() supplier.ID { return supplier.ID(uuid.NewString()) }).
		Handle(t.Context(), command.CreateSupplierCommand{TenantID: r.tid, Actor: r.actor, Details: supplier.Details{
			Name: "Carton Co", Kind: supplier.KindPacking, StateCode: "29", PaymentTermsDays: 45}})
	if err != nil {
		t.Fatal(err)
	}
	r.supplier = sup.SupplierID.String()
	newAppID := func() creditapplication.ID { return creditapplication.ID(uuid.NewString()) }
	r.s = server{log: slog.New(slog.NewTextHandler(io.Discard, nil)), a: app.Application{Now: clock, Commands: app.Commands{
		RecordPayment: command.NewRecordPaymentHandler(inlineUoW{}, inlineUoW{}, commandtest.FakeTargetParties{Bills: r.bills, Openings: r.openings}, r.payments, r.apps, r.bills, r.openings,
			suppliers, nil, oneNumber{}, clock, func() payment.ID { return payment.ID(uuid.NewString()) }, newAppID),
		CancelPayment: command.NewCancelPaymentHandler(inlineUoW{}, inlineUoW{}, r.apps, r.payments, r.bills, r.openings, clock, newAppID),
	}}}
	c := &jwt.Claims{MembershipID: r.actor.String(), TenantID: r.tid.String(), TenantSlug: "acme",
		Permissions: []string{permission.IdentityPermissions.Purchase.Payments.Record}}
	if operator != "" {
		// an impersonation token: its membership is the session's, the actor claim names the operator person
		c.MembershipID, c.Act = uuid.NewString(), &jwt.ActClaim{Sub: operator, SessionID: uuid.NewString(), Reason: "support ticket"}
	}
	r.ctx = tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(r.tid.String()))
	return r
}

// record posts a payment of 100 paise paid on paidOn with one application.
func (r *paymentRig) record(paidOn string, line ApplicationLineDto) *httptest.ResponseRecorder {
	return r.post(PaymentRequest{SupplierID: r.supplier, AmountPaise: 100, Method: "neft", Reference: "UTR1", PaidOn: paidOn,
		Applications: []ApplicationLineDto{line}})
}

// post posts the payment body.
func (r *paymentRig) post(p PaymentRequest) *httptest.ResponseRecorder {
	body, _ := json.Marshal(p)
	req := httptest.NewRequestWithContext(r.ctx, http.MethodPost, "/", strings.NewReader(string(body)))
	rec := httptest.NewRecorder()
	r.s.recordPayment(rec, req)
	return rec
}

// wantRefusal fails unless rec is status with code and, when field is set, errors[field] = [code].
func wantRefusal(t *testing.T, what string, rec *httptest.ResponseRecorder, status int, code, field string) {
	t.Helper()
	var got struct {
		Error  string              `json:"error"`
		Errors map[string][]string `json:"errors"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("%s: %d %q: %v", what, rec.Code, rec.Body.String(), err)
	}
	if rec.Code != status || got.Error != code {
		t.Fatalf("%s: %d %q, want %d %s", what, rec.Code, rec.Body.String(), status, code)
	}
	if field != "" && (len(got.Errors) != 1 || len(got.Errors[field]) != 1 || got.Errors[field][0] != code) {
		t.Fatalf("%s: errors %v, want %s: [%s]", what, got.Errors, field, code)
	}
}

// A payment set against an opening that owes nothing, an on-account payment of the old books or an advance
// imported below zero, answers 409 target_not_open on the wire (the apply-credit vocabulary) naming the line. That
// the refusal writes nothing is TestRecordPayment_RefusalWritesNothing's to prove (integration): the fakes under
// inlineUoW have no rollback, and the payment is written before its lines are settled (ruling F7).
func TestRecordPayment_AnOpeningThatOwesNothingIs409TargetNotOpen(t *testing.T) {
	t.Parallel()
	r := newPaymentRig(t)
	opening := func(kind openingpayable.Kind, open int64) openingpayable.ID {
		o, err := openingpayable.New(openingpayable.NewInput{ID: openingpayable.ID(uuid.NewString()), TenantID: r.tid,
			SupplierID: r.supplier, Kind: kind, BillDate: r.now.AddDate(0, -2, 0), OpenPaise: open,
			ImportID: uuid.NewString(), Actor: r.actor, Now: r.now})
		if err != nil {
			t.Fatal(err)
		}
		if err := r.openings.AddMany(t.Context(), r.tid, []*openingpayable.OpeningPayable{o}); err != nil {
			t.Fatal(err)
		}
		return o.ID()
	}

	for name, id := range map[string]openingpayable.ID{
		"an on-account payment of the old books": opening(openingpayable.KindOnAccount, -40000),
		"an advance imported below zero":         opening(openingpayable.KindBill, -5000),
	} {
		rec := r.record("2026-12-14", ApplicationLineDto{TargetKind: "opening", TargetID: id.String(), AmountPaise: 100})

		wantRefusal(t, name, rec, http.StatusConflict, settlement.CodeTargetNotOpen, "applications[0].target_id")
	}
}

// A payment entered with an application to a bill dated after its paid_on is 422 applied_before_document naming
// the line: money paid on the 10th cannot settle a bill of the 12th as of the 10th. The bill is untouched; that the
// payment is not written either is TestRecordPayment_RefusalWritesNothing's to prove (the fakes have no rollback).
func TestRecordPayment_ABillDatedAfterThePaymentIs422AppliedBeforeDocument(t *testing.T) {
	t.Parallel()
	r := newPaymentRig(t)
	id := bill.ID(uuid.NewString())
	billed := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	r.bills.Bills[id] = bill.UnmarshalFromDB(bill.Snapshot{ID: id, TenantID: r.tid, NumberSeq: 1, SupplierID: r.supplier, InvoiceNo: "INV/12",
		BillDate: billed, DueOn: billed.AddDate(0, 0, 45), Review: bill.ReviewOK, Taxable: 5000, Outstanding: 5000,
		CreatedAt: r.now, UpdatedAt: r.now, CreatedBy: r.actor})

	rec := r.record("2026-12-10", ApplicationLineDto{TargetKind: "bill", TargetID: id.String(), AmountPaise: 100})

	wantRefusal(t, "a bill after the payment", rec, http.StatusUnprocessableEntity, settlement.CodeAppliedBeforeDocument, "applications[0].target_id")
	if r.bills.Bills[id].Outstanding() != 5000 {
		t.Fatalf("a refused payment left the bill outstanding %d", r.bills.Bills[id].Outstanding())
	}
}

// Every apply-credit sentinel answers its own row (the settlement.Code* vocabulary), never 500.
func TestRefusals_ApplyCreditVocabulary(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{creditapplication.ErrExceedsCredit, http.StatusConflict, settlement.CodeExceedsCredit},
		{creditapplication.ErrExceedsOutstanding, http.StatusConflict, settlement.CodeExceedsOutstanding},
		{bill.ErrExceedsOutstanding, http.StatusConflict, settlement.CodeExceedsOutstanding},
		{openingpayable.ErrExceedsOutstanding, http.StatusConflict, settlement.CodeExceedsOutstanding},
		{creditapplication.ErrNotSameParty, http.StatusUnprocessableEntity, settlement.CodeNotSameParty},
		{creditapplication.ErrTargetNotOpen, http.StatusConflict, settlement.CodeTargetNotOpen},
		{creditapplication.ErrSourceNotCredit, http.StatusConflict, settlement.CodeSourceNotCredit},
		{creditapplication.ErrAlreadyReversed, http.StatusConflict, settlement.CodeAlreadyReversed},
		{creditapplication.ErrNotReversible, http.StatusConflict, settlement.CodeReversalNotReversible},
		{creditapplication.ErrAppliedBeforeDocument, http.StatusUnprocessableEntity, settlement.CodeAppliedBeforeDocument},
		{payment.ErrAlreadyCancelled, http.StatusConflict, settlement.CodeAlreadyCancelled},
		{payment.ErrDuplicateReference, http.StatusConflict, settlement.CodePaymentDuplicateReference},
		{creditapplication.ErrNotFound, http.StatusNotFound, "credit_application_not_found"},
		{creditapplication.ErrInvalid, http.StatusUnprocessableEntity, "invalid_credit_application"},
		// a source's own shape refusal wraps its aggregate's class: the specific apply-credit row answers first
		{fmt.Errorf("%w: %w", creditapplication.ErrExceedsOutstanding, bill.ErrExceedsOutstanding), http.StatusConflict, settlement.CodeExceedsOutstanding},
	} {
		rec := httptest.NewRecorder()
		writeRefusal(rec, slog.New(slog.NewTextHandler(io.Discard, nil)), httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil),
			fmt.Errorf("op: %w", tc.err), "test")
		wantRefusal(t, tc.err.Error(), rec, tc.status, tc.code, "")
	}
}

// A refused application line answers its wrapped error's status and code plus errors["applications[i].<field>"];
// a goods-receipt line keeps its lines[i] form; a line wrapping an error no row knows is a 500.
func TestRefusals_LineErrors(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	send := func(err error) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		writeRefusal(rec, log, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil), err, "test")
		return rec
	}

	wantRefusal(t, "a line over the bill", send(&settlement.LineError{Index: 1, Field: "amount_paise", Err: bill.ErrExceedsOutstanding}),
		http.StatusConflict, settlement.CodeExceedsOutstanding, "applications[1].amount_paise")
	wantRefusal(t, "a line naming no bill", send(fmt.Errorf("apply: %w", &settlement.LineError{Index: 3, Field: "target_id", Err: bill.ErrNotFound})),
		http.StatusNotFound, "bill_not_found", "applications[3].target_id")
	wantRefusal(t, "a receipt line", send(&command.LineError{Index: 2, Field: "batch_number", Code: "required"}),
		http.StatusUnprocessableEntity, errCodeValidationFailed, "")
	if rec := send(&settlement.LineError{Index: 0, Field: "target_id", Err: errors.New("disk on fire")}); rec.Code != http.StatusInternalServerError {
		t.Fatalf("an unknown line error: %d %s, want 500", rec.Code, rec.Body.String())
	}
}

// openBill stands a bill of the rig's supplier dated billed, owing outstanding.
func (r *paymentRig) openBill(billed time.Time, outstanding int64) bill.ID {
	id := bill.ID(uuid.NewString())
	r.bills.Bills[id] = bill.UnmarshalFromDB(bill.Snapshot{ID: id, TenantID: r.tid, NumberSeq: 1, SupplierID: r.supplier, InvoiceNo: "INV/" + id.String()[28:],
		BillDate: billed, DueOn: billed.AddDate(0, 0, 45), Review: bill.ReviewOK, Taxable: outstanding, Outstanding: outstanding,
		CreatedAt: r.now, UpdatedAt: r.now, CreatedBy: r.actor})
	return id
}

// Under impersonation the applications a payment makes at entry are authored by LeadKart's operator person, never
// by the session's synthetic membership (the real-author rule; the credit routes stamp the same way).
func TestRecordPayment_AnOperatorAuthorsTheApplicationsAtEntry(t *testing.T) {
	t.Parallel()
	operator := uuid.NewString()
	r := newPaymentRigAs(t, operator)
	b := r.openBill(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), 5000)

	rec := r.record("2026-12-14", ApplicationLineDto{TargetKind: "bill", TargetID: b.String(), AmountPaise: 100})

	if rec.Code != http.StatusCreated {
		t.Fatalf("record: %d %s", rec.Code, rec.Body.String())
	}
	if len(r.apps.Rows) != 1 {
		t.Fatalf("%d applications at entry, want 1", len(r.apps.Rows))
	}
	for _, a := range r.apps.Rows {
		if got := a.Author(); got.OperatorPersonID != operator || got.MembershipID != "" {
			t.Fatalf("author %+v, want the operator person %s and no membership", got, operator)
		}
	}
}

// A cancellation under impersonation is authored by the operator person.
func TestCancelPayment_AnOperatorIsTheAuthor(t *testing.T) {
	t.Parallel()
	operator := uuid.NewString()
	r := newPaymentRigAs(t, operator)
	p, err := payment.New(payment.NewInput{ID: payment.ID(uuid.NewString()), TenantID: r.tid, NumberSeq: 3, Actor: r.actor, SupplierID: r.supplier,
		AmountPaise: 700, Method: payment.MethodNEFT, Reference: "UTR3", PaidOn: time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC), Now: r.now})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.payments.Add(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(r.ctx, http.MethodPost, "/", strings.NewReader(`{"reason":"entered twice"}`))
	req.SetPathValue("paymentId", p.ID().String())
	rec := httptest.NewRecorder()

	r.s.cancelPayment(rec, req)

	if rec.Code != http.StatusNoContent { // the rig's caller may record but not read payments
		t.Fatalf("cancel: %d %s", rec.Code, rec.Body.String())
	}
	if got := r.payments.Payments[p.ID()].CancelledBy(); got.OperatorPersonID != operator || got.MembershipID != "" {
		t.Fatalf("cancelled by %+v, want the operator person %s and no membership", got, operator)
	}
}

// The ids of a payment's body are canonical before any comparison: an upper-case supplier and target are the
// same records. A malformed one is 422 validation_failed naming its field.
func TestRecordPayment_BodyIDsAreCanonical(t *testing.T) {
	t.Parallel()
	r := newPaymentRig(t)
	b := r.openBill(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), 5000)

	rec := r.post(PaymentRequest{SupplierID: strings.ToUpper(r.supplier), AmountPaise: 300, Method: "neft", Reference: "UTR9", PaidOn: "2026-12-14",
		Applications: []ApplicationLineDto{{TargetKind: "bill", TargetID: strings.ToUpper(b.String()), AmountPaise: 300}}})

	if rec.Code != http.StatusCreated || r.bills.Bills[b].Outstanding() != 4700 {
		t.Fatalf("upper-case ids: %d %s, bill owes %d", rec.Code, rec.Body.String(), r.bills.Bills[b].Outstanding())
	}
	for field, req := range map[string]PaymentRequest{
		"supplier_id": {SupplierID: "not-a-uuid", AmountPaise: 100, Method: "neft", PaidOn: "2026-12-14"},
		"applications[1].target_id": {SupplierID: r.supplier, AmountPaise: 100, Method: "neft", PaidOn: "2026-12-14",
			Applications: []ApplicationLineDto{{TargetKind: "bill", TargetID: b.String(), AmountPaise: 50}, {TargetKind: "bill", TargetID: "x", AmountPaise: 50}}},
	} {
		got := r.post(req)
		var body struct {
			Error  string              `json:"error"`
			Errors map[string][]string `json:"errors"`
		}
		if err := json.Unmarshal(got.Body.Bytes(), &body); err != nil || got.Code != http.StatusUnprocessableEntity ||
			body.Error != errCodeValidationFailed || len(body.Errors[field]) != 1 || body.Errors[field][0] != errCodeInvalidID {
			t.Fatalf("malformed %s: %d %s, want 422 validation_failed with %s: [invalid_id]", field, got.Code, got.Body.String(), field)
		}
	}
	if len(r.payments.Payments) != 1 {
		t.Fatalf("%d payments, want only the upper-case one", len(r.payments.Payments))
	}
}

// A cancelled payment offered as a source wraps both sentinels; the table answers the apply's own code,
// source_not_credit, whatever order the rows are in.
func TestRefusals_SourceNotCreditBeatsAlreadyCancelled(t *testing.T) {
	t.Parallel()
	for _, err := range []error{
		fmt.Errorf("%w: %w", creditapplication.ErrSourceNotCredit, payment.ErrAlreadyCancelled),
		fmt.Errorf("%w: %w", payment.ErrAlreadyCancelled, creditapplication.ErrSourceNotCredit),
	} {
		rec := httptest.NewRecorder()
		writeRefusal(rec, slog.New(slog.NewTextHandler(io.Discard, nil)), httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil), err, "test")
		wantRefusal(t, err.Error(), rec, http.StatusConflict, settlement.CodeSourceNotCredit, "")
	}
}
