//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); startWiredPostgresForHTTP bounds its own start.
//
// arch-test:no-synctest — HTTP round trips and Postgres on the real clock.

// Apply credit 3 through the real server: an import's credits applied oldest first for every customer, the preview
// (Task 2) and the confirmation (Task 3), on the orders side.

package ports_test

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	tsdb "github.com/leadkart/leadkart-go/internal/common/testsupport/db"
	stddb "github.com/leadkart/leadkart-go/internal/common/testsupport/stddb"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	identityports "github.com/leadkart/leadkart-go/internal/identity/ports"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

func importCreditsPreviewPath(importID uuid.UUID) string {
	return "/api/v1/orders/imports/" + importID.String() + "/credit-application-proposals"
}

// oneCustomerImport posts, as one import, customer C1's difference credit of 10.00 and its bills of 6.00 (older) and 8.00.
func oneCustomerImport(t *testing.T, w *hosttest.OpeningReceivablesWorld) uuid.UUID {
	t.Helper()
	importID := uuid.New()
	w.Commit(t, importID,
		orderscommand.ImportOpeningReceivableRow{Key: "C1|OLD-1", PartyKey: "C1", BillNumber: "OLD-1", BillDate: "2026-04-01", OpenAmount: "6"},
		orderscommand.ImportOpeningReceivableRow{Key: "C1|NEW-2", PartyKey: "C1", BillNumber: "NEW-2", BillDate: "2026-05-01", OpenAmount: "8"},
		orderscommand.ImportOpeningReceivableRow{Key: "C1#difference", PartyKey: "C1", Entry: "Opening difference", BillDate: "2026-06-01", OpenAmount: "-10"})
	return importID
}

// The import's openings of one customer: a credit of 1,000 and bills of 600 (older) and 800 propose lines of 600 and
// 400, named by the documents' numbers and the customer's name; an unknown import is 404 import_not_found and an id
// that is no UUID 400 invalid_id; nothing is written (the receivables stand).
func TestHTTP_OrdersImportCreditPreview(t *testing.T) {
	t.Parallel()
	w := hosttest.NewOpeningReceivablesWorld(t, "impreview")
	tok := w.Owner.AccessToken
	importID := oneCustomerImport(t, w)

	r := w.F.AuthedJSON(t, http.MethodGet, importCreditsPreviewPath(importID), tok, nil)
	w.F.WantStatus(t, "preview", r, http.StatusOK)
	got := hosttest.DecodeInto[ordersports.ImportCreditPreviewDto](t, r.Body)
	if got.Fingerprint == "" || got.Totals.Parties != 1 || got.Totals.Credits != 1 || got.Totals.BillsSettled != 2 || got.Totals.AmountPaise != 1_000 ||
		got.Totals.CreditLeftPaise != 0 || len(got.Parties) != 1 {
		t.Fatalf("preview = %s", r.Body)
	}
	p := got.Parties[0]
	if p.PartyID != w.CustomerC1 || p.PartyName != "Sharma Medicals" || p.AmountPaise != 1_000 || len(p.Lines) != 2 {
		t.Fatalf("party = %+v", p)
	}
	if l := p.Lines[0]; l.TargetNumber != "OLD-1" || l.AmountPaise != 600 || l.TargetDueOn != "2026-05-01" {
		t.Fatalf("first line = %+v, want 600 on OLD-1 due 2026-05-01", l)
	}
	if l := p.Lines[1]; l.TargetNumber != "NEW-2" || l.AmountPaise != 400 {
		t.Fatalf("second line = %+v, want 400 on NEW-2", l)
	}
	if n := w.Applications(t); n != 0 {
		t.Fatalf("a preview wrote %d applications", n)
	}

	r = w.F.AuthedJSON(t, http.MethodGet, importCreditsPreviewPath(uuid.New()), tok, nil)
	if r.Status != http.StatusNotFound || hosttest.ErrorCode(t, r.Body) != "import_not_found" {
		t.Fatalf("unknown import: %d %s, want 404 import_not_found", r.Status, r.Body)
	}
	r = w.F.AuthedJSON(t, http.MethodGet, "/api/v1/orders/imports/not-a-uuid/credit-application-proposals", tok, nil)
	if r.Status != http.StatusBadRequest {
		t.Fatalf("bad id: %d %s, want 400", r.Status, r.Body)
	}
}

// previewFingerprint is the fingerprint of the import's preview as the caller sees it.
func previewFingerprint(t *testing.T, w *hosttest.OpeningReceivablesWorld, tok string, importID uuid.UUID) string {
	t.Helper()
	r := w.F.AuthedJSON(t, http.MethodGet, importCreditsPreviewPath(importID), tok, nil)
	w.F.WantStatus(t, "preview", r, http.StatusOK)
	return hosttest.DecodeInto[ordersports.ImportCreditPreviewDto](t, r.Body).Fingerprint
}

// The preview's 600 and 400 are written as two applications of the import's credit, by the confirmer, one batch: the
// older bill owes nothing, the newer 400; the answer counts what was written. The same fingerprint confirmed again under
// another command id applies nothing (409 nothing_to_apply), and a malformed fingerprint is a 422 on the field.
func TestHTTP_OrdersImportCredits_PreviewThenCommit(t *testing.T) {
	t.Parallel()
	w := hosttest.NewOpeningReceivablesWorld(t, "imcommit")
	tok := w.Owner.AccessToken
	importID := oneCustomerImport(t, w)
	fp := previewFingerprint(t, w, tok, importID)

	r := w.Confirm(t, tok, importID, uuid.NewString(), fp)
	w.F.WantStatus(t, "confirm", r, http.StatusOK)
	got := hosttest.DecodeInto[ordersports.ApplyImportCreditsResponse](t, r.Body)
	if got.AppliedParties != 1 || got.Applications != 2 || got.AmountPaise != 1_000 || len(got.Skipped) != 0 {
		t.Fatalf("confirm = %s, want one customer, two applications, 1,000", r.Body)
	}
	if o, n := w.OpeningOwes(t, tok, "OLD-1"), w.OpeningOwes(t, tok, "NEW-2"); o != 0 || n != 400 {
		t.Fatalf("after the confirm OLD-1 owes %d and NEW-2 %d, want 0 and 400", o, n)
	}
	if got := hosttest.OwnerRead(t, w.F.Pool, func(ctx context.Context, q *stddb.Queries) (int64, error) {
		return q.CountCreditApplicationsByMember(ctx, stddb.CountCreditApplicationsByMemberParams{TenantID: w.Owner.TenantID, MemberID: w.Owner.MembershipID})
	}); got != 2 {
		t.Fatalf("applications authored by the confirmer = %d, want 2", got)
	}

	// the second confirm: every credit is applied, nothing is proposed
	r = w.Confirm(t, tok, importID, uuid.NewString(), fp)
	if r.Status != http.StatusConflict || hosttest.ErrorCode(t, r.Body) != "nothing_to_apply" {
		t.Fatalf("second confirm: %d %s, want 409 nothing_to_apply", r.Status, r.Body)
	}
	if n := w.Applications(t); n != 2 {
		t.Fatalf("applications after the second confirm = %d, want the first's 2", n)
	}

	r = w.Confirm(t, tok, importID, uuid.NewString(), "not-a-fingerprint")
	if r.Status != http.StatusUnprocessableEntity || hosttest.ErrorCode(t, r.Body) != "validation_failed" {
		t.Fatalf("malformed fingerprint: %d %s, want 422 validation_failed", r.Status, r.Body)
	}
	r = w.Confirm(t, tok, uuid.New(), uuid.NewString(), fp)
	if r.Status != http.StatusNotFound || hosttest.ErrorCode(t, r.Body) != "import_not_found" {
		t.Fatalf("unknown import: %d %s, want 404 import_not_found", r.Status, r.Body)
	}
}

// A confirm replayed under its X-Command-Id answers the stored 200 and writes once.
func TestHTTP_OrdersImportCredits_ReplayWritesOnce(t *testing.T) {
	t.Parallel()
	w := hosttest.NewOpeningReceivablesWorld(t, "imreplay")
	tok := w.Owner.AccessToken
	importID := oneCustomerImport(t, w)
	fp := previewFingerprint(t, w, tok, importID)
	commandID := uuid.NewString()

	first := w.Confirm(t, tok, importID, commandID, fp)
	w.F.WantStatus(t, "confirm", first, http.StatusOK)
	again := w.Confirm(t, tok, importID, commandID, fp)
	w.F.WantStatus(t, "replay", again, http.StatusOK)
	if again.Header.Get("X-Idempotent-Replay") != "true" || string(again.Body) != string(first.Body) {
		t.Fatalf("replay: header %q body %s, want the first answer %s replayed", again.Header.Get("X-Idempotent-Replay"), again.Body, first.Body)
	}
	if n := w.Applications(t); n != 2 {
		t.Fatalf("applications after the replay = %d, want 2", n)
	}
}

// A receipt recorded against one of the import's bills after the preview moves the customer: the confirm skips and lists
// it as changed, writes nothing, and a fresh preview proposes it afresh.
func TestHTTP_OrdersImportCredits_AMovedCustomerIsSkippedThenProposedAfresh(t *testing.T) {
	t.Parallel()
	w := hosttest.NewOpeningReceivablesWorld(t, "immoved")
	tok := w.Owner.AccessToken
	importID := oneCustomerImport(t, w)
	fp := previewFingerprint(t, w, tok, importID)

	newer := hosttest.OpeningIDs(t, w.F, w.Owner.TenantID)["NEW-2"]
	hosttest.RecordReceipt(t, w.F, tok, ordersports.RecordReceiptRequest{CustomerLeadID: w.CustomerC1, AmountPaise: 300, Method: "neft",
		Applications: []ordersports.ApplicationLineDto{{TargetKind: "opening", TargetID: newer, AmountPaise: 300}}})

	r := w.Confirm(t, tok, importID, uuid.NewString(), fp)
	w.F.WantStatus(t, "confirm", r, http.StatusOK)
	got := hosttest.DecodeInto[ordersports.ApplyImportCreditsResponse](t, r.Body)
	if got.AppliedParties != 0 || len(got.Skipped) != 1 || got.Skipped[0].PartyID != w.CustomerC1 || got.Skipped[0].Reason != "changed" ||
		got.Skipped[0].PartyName != "Sharma Medicals" {
		t.Fatalf("confirm = %s, want the customer skipped as changed", r.Body)
	}
	if n := w.Applications(t); n != 1 {
		t.Fatalf("applications = %d, want only the receipt's own", n)
	}
	again := hosttest.DecodeInto[ordersports.ImportCreditPreviewDto](t, w.F.AuthedJSON(t, http.MethodGet, importCreditsPreviewPath(importID), tok, nil).Body)
	if len(again.Parties) != 1 || again.Totals.AmountPaise != 1_000 || again.Fingerprint == fp {
		t.Fatalf("fresh preview = %+v, want the customer proposed afresh on a new fingerprint", again)
	}
}

// LeadKart staff confirm inside an impersonation session: the applications are the operator's, with no member.
func TestHTTP_OrdersImportCredits_OperatorAuthor(t *testing.T) {
	t.Parallel()
	w := hosttest.NewOpeningReceivablesWorld(t, "imoper")
	importID := oneCustomerImport(t, w)
	p := permission.IdentityPermissions
	opPerson := uuid.NewString()
	opTok := hosttest.MintOperatorJWTExact(t, w.F, opPerson, []string{p.Platform.ImpersonationManage, p.Platform.TenantsView}, false)
	sess := w.F.AuthedJSON(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", opTok,
		identityports.CreateImpersonationSessionRequest{TargetTenantID: w.Owner.TenantID, Reason: "apply the import's credits", DurationMinutes: 30})
	w.F.WantStatus(t, "create session", sess, http.StatusCreated)
	session := hosttest.DecodeInto[identityports.CreateImpersonationSessionResponse](t, sess.Body)

	fp := previewFingerprint(t, w, session.AccessToken, importID)
	r := w.Confirm(t, session.AccessToken, importID, uuid.NewString(), fp)
	w.F.WantStatus(t, "operator confirm", r, http.StatusOK)
	if n := hosttest.OwnerRead(t, w.F.Pool, func(ctx context.Context, q *stddb.Queries) (int64, error) {
		return q.CountCreditApplicationsByOperatorWithoutMember(ctx, stddb.CountCreditApplicationsByOperatorWithoutMemberParams{TenantID: w.Owner.TenantID, PersonID: opPerson})
	}); n != 2 {
		t.Fatalf("applications by the operator with no member = %d, want 2", n)
	}
}

// A receipt applied to the import's bill races the confirm for the customer's money lock: whichever commits first, the
// other waits on the lock (never a deadlock or a 5xx), the confirm either applies the customer or skips it as changed,
// and no bill owes below zero and the credit is never overdrawn.
func TestHTTP_OrdersImportCredits_ARacingReceiptNeverOverdrawsTheCredit(t *testing.T) {
	t.Parallel()
	w := hosttest.NewOpeningReceivablesWorld(t, "imrace")
	tok := w.Owner.AccessToken
	importID := oneCustomerImport(t, w)
	fp := previewFingerprint(t, w, tok, importID)
	newer := hosttest.OpeningIDs(t, w.F, w.Owner.TenantID)["NEW-2"]

	var wg sync.WaitGroup
	var confirm, receipt hosttest.HttpResp
	wg.Add(2)
	go func() {
		defer wg.Done()
		confirm = w.Confirm(t, tok, importID, uuid.NewString(), fp)
	}()
	go func() {
		defer wg.Done()
		receipt = w.F.AuthedJSON(t, http.MethodPost, hosttest.ReceiptsPath, tok, ordersports.RecordReceiptRequest{CustomerLeadID: w.CustomerC1, AmountPaise: 800,
			Method: "neft", ReceivedOn: hosttest.BusinessToday(), Applications: []ordersports.ApplicationLineDto{{TargetKind: "opening", TargetID: newer, AmountPaise: 800}}})
	}()
	wg.Wait()

	// the receipt wants all of NEW-2: refused (409 exceeds_outstanding) when the confirm took 400 of it first
	if receipt.Status != http.StatusCreated && receipt.Status != http.StatusConflict {
		t.Fatalf("receipt: %d %s, want 201, or 409 when the confirm took part of the bill first", receipt.Status, receipt.Body)
	}
	w.F.WantStatus(t, "confirm", confirm, http.StatusOK)
	got := hosttest.DecodeInto[ordersports.ApplyImportCreditsResponse](t, confirm.Body)
	switch {
	case got.AppliedParties == 1 && len(got.Skipped) == 0:
		if receipt.Status != http.StatusConflict {
			t.Fatalf("the confirm applied the customer and the receipt was %d, want 409: the bill had no 800 left", receipt.Status)
		}
	case got.AppliedParties == 0 && len(got.Skipped) == 1 && got.Skipped[0].Reason == "changed":
		if receipt.Status != http.StatusCreated {
			t.Fatalf("the confirm skipped the customer as changed but the receipt was %d, want 201", receipt.Status)
		}
	default:
		t.Fatalf("confirm = %s with receipt %d: neither applied nor changed", confirm.Body, receipt.Status)
	}
	for _, number := range []string{"OLD-1", "NEW-2"} {
		if owes := w.OpeningOwes(t, tok, number); owes < 0 {
			t.Fatalf("%s owes %d: overpaid", number, owes)
		}
	}
	if n := hosttest.OwnerRead(t, w.F.Pool, func(ctx context.Context, q *stddb.Queries) (int64, error) {
		return q.CountOpeningCreditsOverdrawn(ctx, w.Owner.TenantID)
	}); n != 0 {
		t.Fatalf("an opening credit holds more than the import's 1,000")
	}
}

// M6: the caller's lead scope over HTTP. A sales member who sees only their own customers is proposed only those, and
// confirming the owner's fingerprint (which covers every customer) applies only theirs, listing nobody else.
func TestHTTP_OrdersImportCredits_LeadScopeOverHTTP(t *testing.T) {
	t.Parallel()
	w := hosttest.NewOpeningReceivablesWorld(t, "imscope")
	owner := w.Owner
	p := permission.IdentityPermissions.Orders
	rep := w.F.CreateMember(t, owner, "rep")
	w.F.AssignRole(t, owner.AccessToken, rep.MembershipID, w.F.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	w.F.GrantOverrides(t, owner.AccessToken, rep.MembershipID, []string{p.Payments.Record, p.Payments.Read}, nil)
	repTok := w.F.LoginToken(t, rep.Email, rep.Password)
	mine := w.AddCustomer(t, "C2", rep.MembershipID)

	importID := uuid.New()
	w.Commit(t, importID,
		orderscommand.ImportOpeningReceivableRow{Key: "C1|OLD-1", PartyKey: "C1", BillNumber: "OLD-1", BillDate: "2026-04-01", OpenAmount: "6"},
		orderscommand.ImportOpeningReceivableRow{Key: "C1#difference", PartyKey: "C1", Entry: "Opening difference", BillDate: "2026-06-01", OpenAmount: "-10"},
		orderscommand.ImportOpeningReceivableRow{Key: "C2|OLD-2", PartyKey: "C2", BillNumber: "OLD-2", BillDate: "2026-04-01", OpenAmount: "7"},
		orderscommand.ImportOpeningReceivableRow{Key: "C2#difference", PartyKey: "C2", Entry: "Opening difference", BillDate: "2026-06-01", OpenAmount: "-5"})

	all := previewFingerprint(t, w, owner.AccessToken, importID)
	r := w.F.AuthedJSON(t, http.MethodGet, importCreditsPreviewPath(importID), repTok, nil)
	w.F.WantStatus(t, "the rep's preview", r, http.StatusOK)
	got := hosttest.DecodeInto[ordersports.ImportCreditPreviewDto](t, r.Body)
	if len(got.Parties) != 1 || got.Parties[0].PartyID != mine || got.Totals.Parties != 1 || got.Fingerprint == all {
		t.Fatalf("the rep's preview = %s, want their own customer alone on a fingerprint of their own", r.Body)
	}

	// the owner's fingerprint covers both customers; the rep's confirm reaches theirs only
	r = w.Confirm(t, repTok, importID, uuid.NewString(), all)
	w.F.WantStatus(t, "the rep's confirm", r, http.StatusOK)
	res := hosttest.DecodeInto[ordersports.ApplyImportCreditsResponse](t, r.Body)
	if res.AppliedParties != 1 || len(res.Skipped) != 0 || res.RemainingParties != 0 {
		t.Fatalf("the rep's confirm = %s, want their customer applied and nobody else listed", r.Body)
	}
	if n := w.OpeningOwes(t, owner.AccessToken, "OLD-1"); n != 600 {
		t.Fatalf("the other customer's bill owes %d, want 600 untouched", n)
	}
	if n := w.OpeningOwes(t, owner.AccessToken, "OLD-2"); n != 200 {
		t.Fatalf("the rep's customer's bill owes %d, want 200", n)
	}
}

// A big import is confirmed in as many answers as its time budget needs, each applying exactly what the person saw:
// following next_fingerprint until nothing remains applies every customer once. The durations are logged.
func TestHTTP_OrdersImportCredits_ABigImportConfirmsToTheEnd(t *testing.T) {
	t.Parallel()
	const customers = 612
	w := hosttest.NewOpeningReceivablesWorld(t, "imbig")
	tok := w.Owner.AccessToken
	importID := uuid.New()
	w.SeedBigImport(t, importID, customers)

	start := time.Now()
	fp := previewFingerprint(t, w, tok, importID)
	t.Logf("preview of %d customers: %s", customers, time.Since(start).Round(time.Millisecond))
	applied, answers := 0, 0
	for fp != "" {
		start = time.Now()
		r := w.Confirm(t, tok, importID, uuid.NewString(), fp)
		w.F.WantStatus(t, "confirm", r, http.StatusOK)
		res := hosttest.DecodeInto[ordersports.ApplyImportCreditsResponse](t, r.Body)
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
	if n := w.Applications(t); n != customers*2 {
		t.Fatalf("applications = %d, want %d", n, customers*2)
	}
}

// I3 on a real database: one credit of 101.00 against 101 bills of 1.00 is applied, as two batches, never skipped.
func TestHTTP_OrdersImportCredits_ACreditAgainst101BillsIsApplied(t *testing.T) {
	t.Parallel()
	w := hosttest.NewOpeningReceivablesWorld(t, "im101")
	tok := w.Owner.AccessToken
	importID := uuid.New()
	rows := []orderscommand.ImportOpeningReceivableRow{{Key: "C1#difference", PartyKey: "C1", Entry: "Opening difference", BillDate: "2026-06-01", OpenAmount: "-101"}}
	for i := 0; i < 101; i++ {
		rows = append(rows, orderscommand.ImportOpeningReceivableRow{Key: fmt.Sprintf("C1|B-%03d", i), PartyKey: "C1", BillNumber: fmt.Sprintf("B-%03d", i),
			BillDate: "2026-04-01", OpenAmount: "1"})
	}
	w.Commit(t, importID, rows...)
	fp := previewFingerprint(t, w, tok, importID)
	r := w.Confirm(t, tok, importID, uuid.NewString(), fp)
	w.F.WantStatus(t, "confirm", r, http.StatusOK)
	res := hosttest.DecodeInto[ordersports.ApplyImportCreditsResponse](t, r.Body)
	if res.AppliedParties != 1 || res.Applications != 101 || res.AmountPaise != 10_100 || len(res.Skipped) != 0 {
		t.Fatalf("confirm = %s, want the customer applied with 101 entries", r.Body)
	}
	if n := w.Applications(t); n != 101 {
		t.Fatalf("applications = %d, want 101", n)
	}
}

// N3: a credit of 101.00 against 101 bills is two batches (100 lines, then 1). The test makes the SECOND batch's insert
// fail with a trigger it creates as the schema owner (the data's own failure seam; no production hook): nothing of the
// first batch remains (no application, no moved balance, no event), the customer is listed failed, and once the fault is
// gone the same fingerprint applies the customer in full.
func TestHTTP_OrdersImportCredits_AFailedSecondBatchLeavesNothingOfTheFirst(t *testing.T) {
	t.Parallel()
	w := hosttest.NewOpeningReceivablesWorld(t, "im2nd")
	tok := w.Owner.AccessToken
	importID := uuid.New()
	first := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	rows := []orderscommand.ImportOpeningReceivableRow{{Key: "C1#difference", PartyKey: "C1", Entry: "Opening difference", BillDate: "2026-06-01", OpenAmount: "-101"}}
	for i := 0; i < 101; i++ { // the bill dates ascend: B-100 is the youngest and so the one line of the second batch
		rows = append(rows, orderscommand.ImportOpeningReceivableRow{Key: fmt.Sprintf("C1|B-%03d", i), PartyKey: "C1", BillNumber: fmt.Sprintf("B-%03d", i),
			BillDate: first.AddDate(0, 0, i).Format(time.DateOnly), OpenAmount: "1"})
	}
	w.Commit(t, importID, rows...)
	fp := previewFingerprint(t, w, tok, importID)
	last := hosttest.OpeningIDs(t, w.F, w.Owner.TenantID)["B-100"]

	outstanding := func() int64 {
		return hosttest.OwnerRead(t, w.F.Pool, func(ctx context.Context, q *stddb.Queries) (int64, error) {
			return q.SumOpeningReceivablesOutstanding(ctx, w.Owner.TenantID)
		})
	}
	balanceBefore := outstanding()
	applied := hosttest.CountWrittenEvents(t, w.F.Pool, "orders.credit_applied.v1")

	hosttest.OwnerDo(t, w.F.Pool, func(conn *pgx.Conn) error {
		q := tsdb.New(conn)
		for _, err := range []error{q.CreateFailTargetsTable(t.Context()), q.CreateFailOnTargetFunction(t.Context()), q.CreateFailOnTargetTriggerOrders(t.Context()), q.InsertFailTarget(t.Context(), &last)} {
			if err != nil {
				return err
			}
		}
		return nil
	})
	r := w.Confirm(t, tok, importID, uuid.NewString(), fp)
	w.F.WantStatus(t, "confirm", r, http.StatusOK)
	res := hosttest.DecodeInto[ordersports.ApplyImportCreditsResponse](t, r.Body)
	if res.AppliedParties != 0 || res.Applications != 0 || len(res.Skipped) != 1 || res.Skipped[0].PartyID != w.CustomerC1 || res.Skipped[0].Reason != "failed" {
		t.Fatalf("confirm = %s, want the customer listed failed and nothing applied", r.Body)
	}
	if n := w.Applications(t); n != 0 {
		t.Fatalf("applications = %d after a failed second batch, want 0 (the first batch rolled back)", n)
	}
	if got := outstanding(); got != balanceBefore {
		t.Fatalf("outstanding moved from %d to %d, want unchanged", balanceBefore, got)
	}
	if got := applied(); got != 0 {
		t.Fatalf("%d credit events written, want none from the failed party", got)
	}

	// the fault gone, the same fingerprint (nothing moved) applies the customer in full: two batches, two events
	hosttest.OwnerDo(t, w.F.Pool, func(conn *pgx.Conn) error {
		return tsdb.New(conn).ClearFailTargets(t.Context())
	})
	r = w.Confirm(t, tok, importID, uuid.NewString(), fp)
	w.F.WantStatus(t, "confirm after the fault", r, http.StatusOK)
	res = hosttest.DecodeInto[ordersports.ApplyImportCreditsResponse](t, r.Body)
	if res.AppliedParties != 1 || res.Applications != 101 || len(res.Skipped) != 0 {
		t.Fatalf("confirm after the fault = %s, want the customer applied", r.Body)
	}
	if got := applied(); got != 2 {
		t.Fatalf("%d credit events written by the good run, want 2 (one per batch)", got)
	}
}
