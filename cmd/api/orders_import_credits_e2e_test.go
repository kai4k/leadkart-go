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
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	identityports "github.com/leadkart/leadkart-go/internal/identity/ports"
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

func importCreditsApplyPath(importID uuid.UUID) string {
	return "/api/v1/orders/imports/" + importID.String() + "/credit-applications"
}

// previewFingerprint is the fingerprint of the import's preview as the caller sees it.
func previewFingerprint(t *testing.T, w *openingReceivablesWorld, tok string, importID uuid.UUID) string {
	t.Helper()
	r := w.f.authedJSON(t, http.MethodGet, importCreditsPreviewPath(importID), tok, nil)
	w.f.wantStatus(t, "preview", r, http.StatusOK)
	return decodeInto[ordersports.ImportCreditPreviewDto](t, r.body).Fingerprint
}

func (w *openingReceivablesWorld) confirm(t *testing.T, tok string, importID uuid.UUID, commandID, fingerprint string) httpResp {
	t.Helper()
	return w.f.doWithHeaders(t, http.MethodPost, importCreditsApplyPath(importID), tok, ordersports.ApplyImportCreditsRequest{Fingerprint: fingerprint},
		map[string]string{"X-Command-Id": commandID})
}

// openingOwes is what the opening bill numbered number owes now (GET /orders/opening-receivables/{id}).
func (w *openingReceivablesWorld) openingOwes(t *testing.T, tok, number string) int64 {
	t.Helper()
	id := openingIDs(t, w.f, w.owner.TenantID)[number]
	r := w.f.authedJSON(t, http.MethodGet, "/api/v1/orders/opening-receivables/"+id, tok, nil)
	w.f.wantStatus(t, "read opening "+number, r, http.StatusOK)
	return decodeInto[ordersports.OpeningReceivableDto](t, r.body).OutstandingPaise
}

func (w *openingReceivablesWorld) applications(t *testing.T) int {
	t.Helper()
	return ownerCount(t, w.f.Pool, `SELECT count(*) FROM orders.credit_applications WHERE tenant_id = $1`, w.owner.TenantID)
}

// The preview's 600 and 400 are written as two applications of the import's credit, by the confirmer, one batch: the
// older bill owes nothing, the newer 400; the answer counts what was written. The same fingerprint confirmed again under
// another command id applies nothing (409 nothing_to_apply), and a malformed fingerprint is a 422 on the field.
func TestE2E_OrdersImportCredits_PreviewThenCommit(t *testing.T) {
	w := newOpeningReceivablesWorld(t, "imcommit")
	tok := w.owner.AccessToken
	importID := oneCustomerImport(t, w)
	fp := previewFingerprint(t, w, tok, importID)

	r := w.confirm(t, tok, importID, uuid.NewString(), fp)
	w.f.wantStatus(t, "confirm", r, http.StatusOK)
	got := decodeInto[ordersports.ApplyImportCreditsResponse](t, r.body)
	if got.AppliedParties != 1 || got.Applications != 2 || got.AmountPaise != 1_000 || len(got.Skipped) != 0 {
		t.Fatalf("confirm = %s, want one customer, two applications, 1,000", r.body)
	}
	if o, n := w.openingOwes(t, tok, "OLD-1"), w.openingOwes(t, tok, "NEW-2"); o != 0 || n != 400 {
		t.Fatalf("after the confirm OLD-1 owes %d and NEW-2 %d, want 0 and 400", o, n)
	}
	if got := ownerCount(t, w.f.Pool, `SELECT count(*) FROM orders.credit_applications WHERE tenant_id = $1 AND created_by_membership_id = $2`,
		w.owner.TenantID, w.owner.MembershipID); got != 2 {
		t.Fatalf("applications authored by the confirmer = %d, want 2", got)
	}

	// the second confirm: every credit is applied, nothing is proposed
	r = w.confirm(t, tok, importID, uuid.NewString(), fp)
	if r.status != http.StatusConflict || errorCode(t, r.body) != "nothing_to_apply" {
		t.Fatalf("second confirm: %d %s, want 409 nothing_to_apply", r.status, r.body)
	}
	if n := w.applications(t); n != 2 {
		t.Fatalf("applications after the second confirm = %d, want the first's 2", n)
	}

	r = w.confirm(t, tok, importID, uuid.NewString(), "not-a-fingerprint")
	if r.status != http.StatusUnprocessableEntity || errorCode(t, r.body) != "validation_failed" {
		t.Fatalf("malformed fingerprint: %d %s, want 422 validation_failed", r.status, r.body)
	}
	r = w.confirm(t, tok, uuid.New(), uuid.NewString(), fp)
	if r.status != http.StatusNotFound || errorCode(t, r.body) != "import_not_found" {
		t.Fatalf("unknown import: %d %s, want 404 import_not_found", r.status, r.body)
	}
}

// A confirm replayed under its X-Command-Id answers the stored 200 and writes once.
func TestE2E_OrdersImportCredits_ReplayWritesOnce(t *testing.T) {
	w := newOpeningReceivablesWorld(t, "imreplay")
	tok := w.owner.AccessToken
	importID := oneCustomerImport(t, w)
	fp := previewFingerprint(t, w, tok, importID)
	commandID := uuid.NewString()

	first := w.confirm(t, tok, importID, commandID, fp)
	w.f.wantStatus(t, "confirm", first, http.StatusOK)
	again := w.confirm(t, tok, importID, commandID, fp)
	w.f.wantStatus(t, "replay", again, http.StatusOK)
	if again.header.Get("X-Idempotent-Replay") != "true" || string(again.body) != string(first.body) {
		t.Fatalf("replay: header %q body %s, want the first answer %s replayed", again.header.Get("X-Idempotent-Replay"), again.body, first.body)
	}
	if n := w.applications(t); n != 2 {
		t.Fatalf("applications after the replay = %d, want 2", n)
	}
}

// A receipt recorded against one of the import's bills after the preview moves the customer: the confirm skips and lists
// it as changed, writes nothing, and a fresh preview proposes it afresh.
func TestE2E_OrdersImportCredits_AMovedCustomerIsSkippedThenProposedAfresh(t *testing.T) {
	w := newOpeningReceivablesWorld(t, "immoved")
	tok := w.owner.AccessToken
	importID := oneCustomerImport(t, w)
	fp := previewFingerprint(t, w, tok, importID)

	newer := openingIDs(t, w.f, w.owner.TenantID)["NEW-2"]
	recordReceipt(t, w.f, tok, ordersports.RecordReceiptRequest{CustomerLeadID: w.customerC1, AmountPaise: 300, Method: "neft",
		Applications: []ordersports.ApplicationLineDto{{TargetKind: "opening", TargetID: newer, AmountPaise: 300}}})

	r := w.confirm(t, tok, importID, uuid.NewString(), fp)
	w.f.wantStatus(t, "confirm", r, http.StatusOK)
	got := decodeInto[ordersports.ApplyImportCreditsResponse](t, r.body)
	if got.AppliedParties != 0 || len(got.Skipped) != 1 || got.Skipped[0].PartyID != w.customerC1 || got.Skipped[0].Reason != "changed" ||
		got.Skipped[0].PartyName != "Sharma Medicals" {
		t.Fatalf("confirm = %s, want the customer skipped as changed", r.body)
	}
	if n := w.applications(t); n != 1 {
		t.Fatalf("applications = %d, want only the receipt's own", n)
	}
	again := decodeInto[ordersports.ImportCreditPreviewDto](t, w.f.authedJSON(t, http.MethodGet, importCreditsPreviewPath(importID), tok, nil).body)
	if len(again.Parties) != 1 || again.Totals.AmountPaise != 1_000 || again.Fingerprint == fp {
		t.Fatalf("fresh preview = %+v, want the customer proposed afresh on a new fingerprint", again)
	}
}

// LeadKart staff confirm inside an impersonation session: the applications are the operator's, with no member.
func TestE2E_OrdersImportCredits_OperatorAuthor(t *testing.T) {
	w := newOpeningReceivablesWorld(t, "imoper")
	importID := oneCustomerImport(t, w)
	p := permission.IdentityPermissions
	opPerson := uuid.NewString()
	opTok := mintOperatorJWTExact(t, w.f, opPerson, []string{p.Platform.ImpersonationManage, p.Platform.TenantsView}, false)
	sess := w.f.authedJSON(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", opTok,
		identityports.CreateImpersonationSessionRequest{TargetTenantID: w.owner.TenantID, Reason: "apply the import's credits", DurationMinutes: 30})
	w.f.wantStatus(t, "create session", sess, http.StatusCreated)
	session := decodeInto[identityports.CreateImpersonationSessionResponse](t, sess.body)

	fp := previewFingerprint(t, w, session.AccessToken, importID)
	r := w.confirm(t, session.AccessToken, importID, uuid.NewString(), fp)
	w.f.wantStatus(t, "operator confirm", r, http.StatusOK)
	if n := ownerCount(t, w.f.Pool, `SELECT count(*) FROM orders.credit_applications WHERE tenant_id = $1 AND operator_person_id = $2
		AND created_by_membership_id IS NULL`, w.owner.TenantID, opPerson); n != 2 {
		t.Fatalf("applications by the operator with no member = %d, want 2", n)
	}
}

// A receipt applied to the import's bill races the confirm for the customer's money lock: whichever commits first, the
// other waits on the lock (never a deadlock or a 5xx), the confirm either applies the customer or skips it as changed,
// and no bill owes below zero and the credit is never overdrawn.
func TestE2E_OrdersImportCredits_ARacingReceiptNeverOverdrawsTheCredit(t *testing.T) {
	w := newOpeningReceivablesWorld(t, "imrace")
	tok := w.owner.AccessToken
	importID := oneCustomerImport(t, w)
	fp := previewFingerprint(t, w, tok, importID)
	newer := openingIDs(t, w.f, w.owner.TenantID)["NEW-2"]

	var wg sync.WaitGroup
	var confirm, receipt httpResp
	wg.Add(2)
	go func() {
		defer wg.Done()
		confirm = w.confirm(t, tok, importID, uuid.NewString(), fp)
	}()
	go func() {
		defer wg.Done()
		receipt = w.f.authedJSON(t, http.MethodPost, receiptsPath, tok, ordersports.RecordReceiptRequest{CustomerLeadID: w.customerC1, AmountPaise: 800,
			Method: "neft", ReceivedOn: businessToday(), Applications: []ordersports.ApplicationLineDto{{TargetKind: "opening", TargetID: newer, AmountPaise: 800}}})
	}()
	wg.Wait()

	// the receipt wants all of NEW-2: refused (409 exceeds_outstanding) when the confirm took 400 of it first
	if receipt.status != http.StatusCreated && receipt.status != http.StatusConflict {
		t.Fatalf("receipt: %d %s, want 201, or 409 when the confirm took part of the bill first", receipt.status, receipt.body)
	}
	w.f.wantStatus(t, "confirm", confirm, http.StatusOK)
	got := decodeInto[ordersports.ApplyImportCreditsResponse](t, confirm.body)
	switch {
	case got.AppliedParties == 1 && len(got.Skipped) == 0:
		if receipt.status != http.StatusConflict {
			t.Fatalf("the confirm applied the customer and the receipt was %d, want 409: the bill had no 800 left", receipt.status)
		}
	case got.AppliedParties == 0 && len(got.Skipped) == 1 && got.Skipped[0].Reason == "changed":
		if receipt.status != http.StatusCreated {
			t.Fatalf("the confirm skipped the customer as changed but the receipt was %d, want 201", receipt.status)
		}
	default:
		t.Fatalf("confirm = %s with receipt %d: neither applied nor changed", confirm.body, receipt.status)
	}
	for _, number := range []string{"OLD-1", "NEW-2"} {
		if owes := w.openingOwes(t, tok, number); owes < 0 {
			t.Fatalf("%s owes %d: overpaid", number, owes)
		}
	}
	if n := ownerCount(t, w.f.Pool, `SELECT count(*) FROM orders.receivables WHERE tenant_id = $1 AND document_kind = 'opening' AND outstanding_paise < -1000`,
		w.owner.TenantID); n != 0 {
		t.Fatalf("an opening credit holds more than the import's 1,000")
	}
}
