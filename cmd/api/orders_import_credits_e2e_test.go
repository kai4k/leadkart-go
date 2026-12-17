//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); startWiredPostgresForHTTP bounds its own start.
//
// arch-test:no-synctest — HTTP round trips and Postgres on the real clock.
//
// arch-test:raw-sql-justified — the proofs count the rows of orders.credit_applications as the database owner: a preview
// writes nothing, a confirm writes its applications once.

// Apply credit 3 through the real server: an import's credits applied oldest first for every customer, the preview
// (Task 2) and the confirmation (Task 3), on the orders side.

package main

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

func importCreditsPreviewPath(importID uuid.UUID) string {
	return "/api/v1/orders/imports/" + importID.String() + "/credit-application-proposals"
}

// oneCustomerImport posts, as one import, customer C1's difference credit of 10.00 and its bills of 6.00 (older) and 8.00.
func oneCustomerImport(t *testing.T, w *openingReceivablesWorld) uuid.UUID {
	t.Helper()
	importID := uuid.New()
	w.commit(t, importID,
		orderscommand.ImportOpeningReceivableRow{Key: "C1|OLD-1", PartyKey: "C1", BillNumber: "OLD-1", BillDate: "2026-04-01", OpenAmount: "6"},
		orderscommand.ImportOpeningReceivableRow{Key: "C1|NEW-2", PartyKey: "C1", BillNumber: "NEW-2", BillDate: "2026-05-01", OpenAmount: "8"},
		orderscommand.ImportOpeningReceivableRow{Key: "C1#difference", PartyKey: "C1", Entry: "Opening difference", BillDate: "2026-06-01", OpenAmount: "-10"})
	return importID
}

// The import's openings of one customer: a credit of 1,000 and bills of 600 (older) and 800 propose lines of 600 and
// 400, named by the documents' numbers and the customer's name; an unknown import is 404 import_not_found and an id
// that is no UUID 400 invalid_id; nothing is written (the receivables stand).
func TestE2E_OrdersImportCreditPreview(t *testing.T) {
	w := newOpeningReceivablesWorld(t, "impreview")
	tok := w.owner.AccessToken
	importID := oneCustomerImport(t, w)

	r := w.f.authedJSON(t, http.MethodGet, importCreditsPreviewPath(importID), tok, nil)
	w.f.wantStatus(t, "preview", r, http.StatusOK)
	got := decodeInto[ordersports.ImportCreditPreviewDto](t, r.body)
	if got.Fingerprint == "" || got.Totals.Parties != 1 || got.Totals.Credits != 1 || got.Totals.BillsSettled != 2 || got.Totals.AmountPaise != 1_000 ||
		got.Totals.CreditLeftPaise != 0 || len(got.Parties) != 1 {
		t.Fatalf("preview = %s", r.body)
	}
	p := got.Parties[0]
	if p.PartyID != w.customerC1 || p.PartyName != "Sharma Medicals" || p.AmountPaise != 1_000 || len(p.Lines) != 2 {
		t.Fatalf("party = %+v", p)
	}
	if l := p.Lines[0]; l.TargetNumber != "OLD-1" || l.AmountPaise != 600 || l.TargetDueOn != "2026-05-01" {
		t.Fatalf("first line = %+v, want 600 on OLD-1 due 2026-05-01", l)
	}
	if l := p.Lines[1]; l.TargetNumber != "NEW-2" || l.AmountPaise != 400 {
		t.Fatalf("second line = %+v, want 400 on NEW-2", l)
	}
	if n := ownerCount(t, w.f.Pool, `SELECT count(*) FROM orders.credit_applications WHERE tenant_id = $1`, w.owner.TenantID); n != 0 {
		t.Fatalf("a preview wrote %d applications", n)
	}

	r = w.f.authedJSON(t, http.MethodGet, importCreditsPreviewPath(uuid.New()), tok, nil)
	if r.status != http.StatusNotFound || errorCode(t, r.body) != "import_not_found" {
		t.Fatalf("unknown import: %d %s, want 404 import_not_found", r.status, r.body)
	}
	r = w.f.authedJSON(t, http.MethodGet, "/api/v1/orders/imports/not-a-uuid/credit-application-proposals", tok, nil)
	if r.status != http.StatusBadRequest {
		t.Fatalf("bad id: %d %s, want 400", r.status, r.body)
	}
}
