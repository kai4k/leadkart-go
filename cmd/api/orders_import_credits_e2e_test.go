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
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	identityports "github.com/leadkart/leadkart-go/internal/identity/ports"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount"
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

// addCustomer lands a second imported customer of the world, assigned to the member, under the import key.
func (w *openingReceivablesWorld) addCustomer(t *testing.T, key, assignee string) string {
	t.Helper()
	lead := w.f.seedLeadAssignedTo(t, w.owner.TenantID, assignee)
	origin, err := bulkimport.NewOrigin(uuid.New(), key)
	if err != nil {
		t.Fatal(err)
	}
	thirty := 30
	account, err := customeraccount.NewImported(tenant.ID(w.owner.TenantID), lead, &thirty, nil, origin, membership.ID(w.owner.MembershipID), uuid.Nil, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if err := ordersadapters.NewCustomerAccountRepository(w.f.Pool, pg.NewTransactor(w.f.Pool)).
		AddMany(t.Context(), tenant.ID(w.owner.TenantID), []*customeraccount.Account{account}); err != nil {
		t.Fatalf("land the customer account: %v", err)
	}
	return lead
}

// M6: the caller's lead scope over HTTP. A sales member who sees only their own customers is proposed only those, and
// confirming the owner's fingerprint (which covers every customer) applies only theirs, listing nobody else.
func TestE2E_OrdersImportCredits_LeadScopeOverHTTP(t *testing.T) {
	w := newOpeningReceivablesWorld(t, "imscope")
	owner := w.owner
	p := permission.IdentityPermissions.Orders
	rep := w.f.createMember(t, owner, "rep")
	w.f.assignRole(t, owner.AccessToken, rep.membershipID, w.f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	w.f.grantOverrides(t, owner.AccessToken, rep.membershipID, []string{p.Payments.Record, p.Payments.Read}, nil)
	repTok := w.f.loginToken(t, rep.email, rep.password)
	mine := w.addCustomer(t, "C2", rep.membershipID)

	importID := uuid.New()
	w.commit(t, importID,
		orderscommand.ImportOpeningReceivableRow{Key: "C1|OLD-1", PartyKey: "C1", BillNumber: "OLD-1", BillDate: "2026-04-01", OpenAmount: "6"},
		orderscommand.ImportOpeningReceivableRow{Key: "C1#difference", PartyKey: "C1", Entry: "Opening difference", BillDate: "2026-06-01", OpenAmount: "-10"},
		orderscommand.ImportOpeningReceivableRow{Key: "C2|OLD-2", PartyKey: "C2", BillNumber: "OLD-2", BillDate: "2026-04-01", OpenAmount: "7"},
		orderscommand.ImportOpeningReceivableRow{Key: "C2#difference", PartyKey: "C2", Entry: "Opening difference", BillDate: "2026-06-01", OpenAmount: "-5"})

	all := previewFingerprint(t, w, owner.AccessToken, importID)
	r := w.f.authedJSON(t, http.MethodGet, importCreditsPreviewPath(importID), repTok, nil)
	w.f.wantStatus(t, "the rep's preview", r, http.StatusOK)
	got := decodeInto[ordersports.ImportCreditPreviewDto](t, r.body)
	if len(got.Parties) != 1 || got.Parties[0].PartyID != mine || got.Totals.Parties != 1 || got.Fingerprint == all {
		t.Fatalf("the rep's preview = %s, want their own customer alone on a fingerprint of their own", r.body)
	}

	// the owner's fingerprint covers both customers; the rep's confirm reaches theirs only
	r = w.confirm(t, repTok, importID, uuid.NewString(), all)
	w.f.wantStatus(t, "the rep's confirm", r, http.StatusOK)
	res := decodeInto[ordersports.ApplyImportCreditsResponse](t, r.body)
	if res.AppliedParties != 1 || len(res.Skipped) != 0 || res.RemainingParties != 0 {
		t.Fatalf("the rep's confirm = %s, want their customer applied and nobody else listed", r.body)
	}
	if n := w.openingOwes(t, owner.AccessToken, "OLD-1"); n != 600 {
		t.Fatalf("the other customer's bill owes %d, want 600 untouched", n)
	}
	if n := w.openingOwes(t, owner.AccessToken, "OLD-2"); n != 200 {
		t.Fatalf("the rep's customer's bill owes %d, want 200", n)
	}
}

// seedBigImport posts one import of n customers as the schema owner (foreign keys off: the confirm, not the import, is
// under test): per customer an on-account credit of 10.00 and two bills of 6.00, with their receivables.
func (w *openingReceivablesWorld) seedBigImport(t *testing.T, importID uuid.UUID, n int) {
	t.Helper()
	ownerDo(t, w.f.Pool, func(conn *pgx.Conn) error {
		return w.seedBig(t, conn, importID, n)
	})
}

func (w *openingReceivablesWorld) seedBig(t *testing.T, conn *pgx.Conn, importID uuid.UUID, n int) error {
	t.Helper()
	if _, err := conn.Exec(t.Context(), `SET session_replication_role = replica`); err != nil {
		return err
	}
	const rows = `(SELECT g, g % 3 AS m, g / 3 AS j FROM generate_series(0, $3::int * 3 - 1) g) s`
	for _, stmt := range []string{
		`INSERT INTO orders.opening_receivables (id, tenant_id, customer_lead_id, kind, number, bill_date, due_on, terms_days, open_paise, import_id,
		        created_at, created_by_membership_id)
		   SELECT md5($1::text || 'op' || s.g)::uuid, $1::uuid, md5($1::text || 'c' || s.j)::uuid,
		          CASE WHEN s.m = 0 THEN 'on_account' ELSE 'bill' END, CASE WHEN s.m = 0 THEN 'OA-' ELSE 'B-' END || s.g,
		          current_date - 200 + s.m, current_date - 200 + s.m + CASE WHEN s.m = 0 THEN 0 ELSE 30 END, CASE WHEN s.m = 0 THEN 0 ELSE 30 END,
		          CASE WHEN s.m = 0 THEN -1000 ELSE 600 END, $2::uuid, now(), $4::uuid
		   FROM ` + rows,
		`INSERT INTO orders.receivables (tenant_id, opening_receivable_id, customer_lead_id, invoice_number, issued_at, billed_paise, received_paise,
		        credited_paise, outstanding_paise, updated_at, created_by_membership_id, due_on)
		   SELECT $1::uuid, md5($1::text || 'op' || s.g)::uuid, md5($1::text || 'c' || s.j)::uuid,
		          CASE WHEN s.m = 0 THEN 'OA-' ELSE 'B-' END || s.g, now(), CASE WHEN s.m = 0 THEN -1000 ELSE 600 END, 0, 0,
		          CASE WHEN s.m = 0 THEN -1000 ELSE 600 END, now(), $4::uuid, current_date - 170 + s.m
		   FROM ` + rows + ` WHERE $2::uuid IS NOT NULL`,
	} {
		if _, err := conn.Exec(t.Context(), stmt, w.owner.TenantID, importID, n, w.owner.MembershipID); err != nil {
			return fmt.Errorf("seed the import: %w", err)
		}
	}
	return nil
}

// A big import is confirmed in as many answers as its time budget needs, each applying exactly what the person saw:
// following next_fingerprint until nothing remains applies every customer once. The durations are logged.
func TestE2E_OrdersImportCredits_ABigImportConfirmsToTheEnd(t *testing.T) {
	const customers = 612
	w := newOpeningReceivablesWorld(t, "imbig")
	tok := w.owner.AccessToken
	importID := uuid.New()
	w.seedBigImport(t, importID, customers)

	start := time.Now()
	fp := previewFingerprint(t, w, tok, importID)
	t.Logf("preview of %d customers: %s", customers, time.Since(start).Round(time.Millisecond))
	applied, answers := 0, 0
	for fp != "" {
		start = time.Now()
		r := w.confirm(t, tok, importID, uuid.NewString(), fp)
		w.f.wantStatus(t, "confirm", r, http.StatusOK)
		res := decodeInto[ordersports.ApplyImportCreditsResponse](t, r.body)
		t.Logf("confirm %d: applied %d, remaining %d in %s", answers+1, res.AppliedParties, res.RemainingParties, time.Since(start).Round(time.Millisecond))
		if len(res.Skipped) != 0 || res.AppliedParties+res.RemainingParties == 0 {
			t.Fatalf("confirm applied %d, remaining %d, skipped %d, want progress and nobody skipped", res.AppliedParties, res.RemainingParties, len(res.Skipped))
		}
		applied += res.AppliedParties
		fp = res.NextFingerprint
		if answers++; answers > customers {
			t.Fatal("the confirms made no progress")
		}
	}
	if applied != customers {
		t.Fatalf("applied %d customers over %d answers, want %d", applied, answers, customers)
	}
	if n := w.applications(t); n != customers*2 {
		t.Fatalf("applications = %d, want %d", n, customers*2)
	}
}

// I3 on a real database: one credit of 101.00 against 101 bills of 1.00 is applied, as two batches, never skipped.
func TestE2E_OrdersImportCredits_ACreditAgainst101BillsIsApplied(t *testing.T) {
	w := newOpeningReceivablesWorld(t, "im101")
	tok := w.owner.AccessToken
	importID := uuid.New()
	rows := []orderscommand.ImportOpeningReceivableRow{{Key: "C1#difference", PartyKey: "C1", Entry: "Opening difference", BillDate: "2026-06-01", OpenAmount: "-101"}}
	for i := 0; i < 101; i++ {
		rows = append(rows, orderscommand.ImportOpeningReceivableRow{Key: fmt.Sprintf("C1|B-%03d", i), PartyKey: "C1", BillNumber: fmt.Sprintf("B-%03d", i),
			BillDate: "2026-04-01", OpenAmount: "1"})
	}
	w.commit(t, importID, rows...)
	fp := previewFingerprint(t, w, tok, importID)
	r := w.confirm(t, tok, importID, uuid.NewString(), fp)
	w.f.wantStatus(t, "confirm", r, http.StatusOK)
	res := decodeInto[ordersports.ApplyImportCreditsResponse](t, r.body)
	if res.AppliedParties != 1 || res.Applications != 101 || res.AmountPaise != 10_100 || len(res.Skipped) != 0 {
		t.Fatalf("confirm = %s, want the customer applied with 101 entries", r.body)
	}
	if n := w.applications(t); n != 101 {
		t.Fatalf("applications = %d, want 101", n)
	}
}

// N3: a credit of 101.00 against 101 bills is two batches (100 lines, then 1). The test makes the SECOND batch's insert
// fail with a trigger it creates as the schema owner (the data's own failure seam; no production hook): nothing of the
// first batch remains (no application, no moved balance, no event), the customer is listed failed, and once the fault is
// gone the same fingerprint applies the customer in full.
func TestE2E_OrdersImportCredits_AFailedSecondBatchLeavesNothingOfTheFirst(t *testing.T) {
	w := newOpeningReceivablesWorld(t, "im2nd")
	tok := w.owner.AccessToken
	importID := uuid.New()
	first := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	rows := []orderscommand.ImportOpeningReceivableRow{{Key: "C1#difference", PartyKey: "C1", Entry: "Opening difference", BillDate: "2026-06-01", OpenAmount: "-101"}}
	for i := 0; i < 101; i++ { // the bill dates ascend: B-100 is the youngest and so the one line of the second batch
		rows = append(rows, orderscommand.ImportOpeningReceivableRow{Key: fmt.Sprintf("C1|B-%03d", i), PartyKey: "C1", BillNumber: fmt.Sprintf("B-%03d", i),
			BillDate: first.AddDate(0, 0, i).Format(time.DateOnly), OpenAmount: "1"})
	}
	w.commit(t, importID, rows...)
	fp := previewFingerprint(t, w, tok, importID)
	last := openingIDs(t, w.f, w.owner.TenantID)["B-100"]

	const outstanding = `SELECT coalesce(sum(outstanding_paise), 0) FROM orders.receivables WHERE tenant_id = $1 AND opening_receivable_id IS NOT NULL`
	balanceBefore := ownerCount(t, w.f.Pool, outstanding, w.owner.TenantID)
	eventsBefore := topicEvents(t, w.f.Pool, "orders.events")

	ownerDo(t, w.f.Pool, func(conn *pgx.Conn) error {
		_, err := conn.Exec(t.Context(), `CREATE FUNCTION public.zz_fail_second_batch() RETURNS trigger LANGUAGE plpgsql AS $f$
			BEGIN IF NEW.target_id::text = '`+last+`' THEN RAISE EXCEPTION 'test: the second batch fails'; END IF; RETURN NEW; END $f$;
			CREATE TRIGGER zz_fail_second_batch BEFORE INSERT ON orders.credit_applications FOR EACH ROW EXECUTE FUNCTION public.zz_fail_second_batch()`)
		return err
	})
	r := w.confirm(t, tok, importID, uuid.NewString(), fp)
	w.f.wantStatus(t, "confirm", r, http.StatusOK)
	res := decodeInto[ordersports.ApplyImportCreditsResponse](t, r.body)
	if res.AppliedParties != 0 || res.Applications != 0 || len(res.Skipped) != 1 || res.Skipped[0].PartyID != w.customerC1 || res.Skipped[0].Reason != "failed" {
		t.Fatalf("confirm = %s, want the customer listed failed and nothing applied", r.body)
	}
	if n := w.applications(t); n != 0 {
		t.Fatalf("applications = %d after a failed second batch, want 0 (the first batch rolled back)", n)
	}
	if got := ownerCount(t, w.f.Pool, outstanding, w.owner.TenantID); got != balanceBefore {
		t.Fatalf("outstanding moved from %d to %d, want unchanged", balanceBefore, got)
	}
	if got := topicEvents(t, w.f.Pool, "orders.events"); got != eventsBefore {
		t.Fatalf("orders events %d -> %d, want none from the failed party", eventsBefore, got)
	}

	// the fault gone, the same fingerprint (nothing moved) applies the customer in full: two batches, two events
	ownerDo(t, w.f.Pool, func(conn *pgx.Conn) error {
		_, err := conn.Exec(t.Context(), `DROP TRIGGER zz_fail_second_batch ON orders.credit_applications; DROP FUNCTION public.zz_fail_second_batch()`)
		return err
	})
	r = w.confirm(t, tok, importID, uuid.NewString(), fp)
	w.f.wantStatus(t, "confirm after the fault", r, http.StatusOK)
	res = decodeInto[ordersports.ApplyImportCreditsResponse](t, r.body)
	if res.AppliedParties != 1 || res.Applications != 101 || len(res.Skipped) != 0 {
		t.Fatalf("confirm after the fault = %s, want the customer applied", r.body)
	}
	if got := topicEvents(t, w.f.Pool, "orders.events"); got != eventsBefore+2 {
		t.Fatalf("orders events %d -> %d after the good run, want 2 more (one per batch)", eventsBefore, got)
	}
}

// topicEvents counts the outbox envelopes bound for one module topic, through the sanctioned outbox helper.
func topicEvents(t *testing.T, pool *pgxpool.Pool, topic string) int {
	t.Helper()
	n := 0
	for _, row := range messagingtest.DrainOutbox(t.Context(), t, pool) {
		if row.DestinationTopic == topic {
			n++
		}
	}
	return n
}
