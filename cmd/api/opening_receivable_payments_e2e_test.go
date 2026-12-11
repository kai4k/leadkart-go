//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); startWiredPostgresForHTTP bounds its
// own start; no goroutines.
//
// arch-test:no-synctest — HTTP round trips and Postgres on the real clock.
//
// arch-test:raw-sql-justified — the proofs count orders.payments rows of the opening receivable as the
// database owner: a refused write must leave none.

package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// POST /api/v1/orders/opening-receivables/{id}/payments through the real mux (final review I4): a
// receipt against a customer's opening bill, gated by orders.payments.record and the lead scope.
func TestE2E_OpeningReceivablePayments_RecordsAReceiptOnce(t *testing.T) {
	w := newOpeningBillsWorld(t, "openpay")
	res := w.commit(t, uuid.New(), orderscommand.ImportOpeningBillRow{
		Key: "C1|INV-88", PartyKind: "Customer", PartyKey: "C1", BillNumber: "INV-88", BillDate: "2026-04-10", OpenAmount: "2500"})
	id := res.Results[0].ID
	if id == "" {
		t.Fatalf("the opening bill did not land: %+v", res.Results)
	}
	path := "/api/v1/orders/opening-receivables/" + id
	pay := func(tok string, body ordersports.RecordPaymentRequest) httpResp {
		t.Helper()
		h := map[string]string{"X-Command-Id": uuid.NewString()}
		for k, v := range w.headers {
			h[k] = v
		}
		return w.f.doWithHeaders(t, http.MethodPost, path+"/payments", tok, body, h)
	}
	payments := func() int {
		t.Helper()
		return ownerCount(t, w.f.Pool, `SELECT count(*) FROM orders.payments WHERE opening_receivable_id = $1`, id)
	}

	// the gate: a Sales Executive with orders.payments.record revoked is 403, nothing written
	exec := w.f.roleIDByName(t, w.owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive)
	noGrant := w.f.createMember(t, w.owner, "nopay")
	w.f.assignRole(t, w.owner.AccessToken, noGrant.membershipID, exec)
	w.f.grantOverrides(t, w.owner.AccessToken, noGrant.membershipID, []string{}, []string{permission.IdentityPermissions.Orders.Payments.Record})
	receipt := ordersports.RecordPaymentRequest{Kind: "full", Method: "upi", AmountPaise: 100000, ExternalReference: "UTR-1"}
	if r := pay(w.f.loginToken(t, noGrant.email, noGrant.password), receipt); r.status != http.StatusForbidden {
		t.Fatalf("without orders.payments.record = %d %s, want 403", r.status, r.body)
	}

	// the lead scope: a Sales Executive (orders.payments.record, own leads) who cannot see C1 is 404, nothing written
	ownScope := w.f.createMember(t, w.owner, "ownpay")
	w.f.assignRole(t, w.owner.AccessToken, ownScope.membershipID, exec)
	if r := pay(w.f.loginToken(t, ownScope.email, ownScope.password), receipt); r.status != http.StatusNotFound ||
		errorCode(t, r.body) != "opening_receivable_not_found" {
		t.Fatalf("outside the lead scope = %d %s, want 404 opening_receivable_not_found", r.status, r.body)
	}
	if n := payments(); n != 0 {
		t.Fatalf("refused writes recorded %d payments", n)
	}

	// 201 {payment_id}; the outstanding moves in the same transaction
	r := pay(w.owner.AccessToken, receipt)
	w.f.wantStatus(t, "receipt", r, http.StatusCreated)
	created := decodeInto[ordersports.RecordPaymentResponse](t, r.body)
	if _, err := uuid.Parse(created.PaymentID); err != nil {
		t.Fatalf("201 body = %s, want {payment_id}", r.body)
	}
	get := w.f.doWithHeaders(t, http.MethodGet, path, w.owner.AccessToken, nil, w.headers)
	w.f.wantStatus(t, "GET opening receivable", get, http.StatusOK)
	if o := decodeInto[ordersports.OpeningReceivableDto](t, get.body); o.ReceivedPaise != 100000 || o.OutstandingPaise != 150000 ||
		len(o.Payments) != 1 || o.Payments[0].ID != created.PaymentID {
		t.Fatalf("after the receipt: %s, want 1000 received, 1500 outstanding and the payment listed", get.body)
	}

	// 409: the external reference is taken
	if r := pay(w.owner.AccessToken, receipt); r.status != http.StatusConflict || errorCode(t, r.body) != "payment_duplicate_reference" {
		t.Fatalf("a second UTR-1 = %d %s, want 409 payment_duplicate_reference", r.status, r.body)
	}

	// 422: never a token, never a cheque (ruling 17); the text limits answer their codes
	for name, c := range map[string]struct {
		body ordersports.RecordPaymentRequest
		code string
	}{
		"token":             {ordersports.RecordPaymentRequest{Kind: "token", Method: "upi", AmountPaise: 100}, "validation_failed"},
		"cheque":            {ordersports.RecordPaymentRequest{Kind: "full", Method: "cheque", AmountPaise: 100}, "validation_failed"},
		"long reference":    {ordersports.RecordPaymentRequest{Kind: "full", Method: "upi", AmountPaise: 100, ExternalReference: strings.Repeat("R", 101)}, "external_reference_too_long"},
		"long notes":        {ordersports.RecordPaymentRequest{Kind: "full", Method: "upi", AmountPaise: 100, Notes: strings.Repeat("n", 2001)}, "notes_too_long"},
		"a NUL in the note": {ordersports.RecordPaymentRequest{Kind: "full", Method: "upi", AmountPaise: 100, Notes: "paid\x00"}, "notes_invalid_characters"},
	} {
		if r := pay(w.owner.AccessToken, c.body); r.status != http.StatusUnprocessableEntity || errorCode(t, r.body) != c.code {
			t.Errorf("%s = %d %s, want 422 %s", name, r.status, r.body, c.code)
		}
	}
	if n := payments(); n != 1 {
		t.Fatalf("%d payments, want only the one receipt", n)
	}
}
