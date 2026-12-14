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
}

func newPaymentRig(t *testing.T) *paymentRig {
	t.Helper()
	r := &paymentRig{now: time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC), tid: tenant.ID(uuid.NewString()), actor: membership.ID(uuid.NewString()),
		payments: paymenttest.NewFakeRepository(), bills: billtest.NewFakeRepository(), openings: openingpayabletest.NewFakeRepository()}
	clock := func() time.Time { return r.now }
	suppliers := suppliertest.NewFakeRepository()
	sup, err := command.NewCreateSupplierHandler(suppliers, clock, func() supplier.ID { return supplier.ID(uuid.NewString()) }).
		Handle(t.Context(), command.CreateSupplierCommand{TenantID: r.tid, Actor: r.actor, Details: supplier.Details{
			Name: "Carton Co", Kind: supplier.KindPacking, StateCode: "29", PaymentTermsDays: 45}})
	if err != nil {
		t.Fatal(err)
	}
	r.supplier = sup.SupplierID.String()
	r.s = server{log: slog.New(slog.NewTextHandler(io.Discard, nil)), a: app.Application{Now: clock, Commands: app.Commands{
		RecordPayment: command.NewRecordPaymentHandler(inlineUoW{}, r.payments, creditapplicationtest.NewFakeRepository(), r.bills, r.openings,
			suppliers, nil, oneNumber{}, clock, func() payment.ID { return payment.ID(uuid.NewString()) },
			func() creditapplication.ID { return creditapplication.ID(uuid.NewString()) }),
	}}}
	c := &jwt.Claims{MembershipID: r.actor.String(), TenantID: r.tid.String(), TenantSlug: "acme",
		Permissions: []string{permission.IdentityPermissions.Purchase.Payments.Record}}
	r.ctx = tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(r.tid.String()))
	return r
}

// record posts a payment of 100 paise paid on paidOn with one application.
func (r *paymentRig) record(paidOn string, line ApplicationLineDto) *httptest.ResponseRecorder {
	body, _ := json.Marshal(PaymentRequest{SupplierID: r.supplier, AmountPaise: 100, Method: "neft", Reference: "UTR1", PaidOn: paidOn,
		Applications: []ApplicationLineDto{line}})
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
// imported below zero, answers 409 target_not_open on the wire (the apply-credit vocabulary) naming the line, and
// no payment is written.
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
	if len(r.payments.Payments) != 0 {
		t.Fatalf("a refused payment wrote %d rows", len(r.payments.Payments))
	}
}

// A payment entered with an application to a bill dated after its paid_on is 422 applied_before_document naming
// the line: money paid on the 10th cannot settle a bill of the 12th as of the 10th. Nothing is written.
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
	if len(r.payments.Payments) != 0 || r.bills.Bills[id].Outstanding() != 5000 {
		t.Fatalf("a refused payment wrote %d payments, bill outstanding %d", len(r.payments.Payments), r.bills.Bills[id].Outstanding())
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
