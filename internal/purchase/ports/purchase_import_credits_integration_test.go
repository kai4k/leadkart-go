//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses context.WithTimeout(90s) internally;
// every request carries t.Context().
//
// arch-test:no-synctest — HTTP round trips and Postgres on the real clock.

// Apply credit 3 through the real server, the purchase side: an import's credits applied oldest first for every
// supplier, the preview and the confirmation.

package ports_test

import (
	"context"
	tsdb "github.com/leadkart/leadkart-go/internal/common/testsupport/db"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/host"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	identityports "github.com/leadkart/leadkart-go/internal/identity/ports"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
	purchaseadapters "github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	purchaseports "github.com/leadkart/leadkart-go/internal/purchase/ports"
	"github.com/leadkart/leadkart-go/internal/purchase/purchasetest"
)

// The import's credit of 1,000 and bills of 600 (older) and 800 propose lines of 600 and 400, named by the documents'
// numbers; an unknown import is 404 import_not_found and an id that is no UUID 400; nothing is written.
func TestHTTP_PurchaseImportCreditPreview(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	importID, ids := r.ImportedSupplier(t)

	got := r.ImportPreview(t, importID)
	if got.Fingerprint == "" || got.Totals.Parties != 1 || got.Totals.Credits != 1 || got.Totals.BillsSettled != 2 || got.Totals.AmountPaise != 1_000 ||
		got.Totals.CreditLeftPaise != 0 || len(got.Parties) != 1 {
		t.Fatalf("preview = %+v", got)
	}
	p := got.Parties[0]
	if p.PartyID != r.SupplierID || p.PartyName == "" || p.AmountPaise != 1_000 || len(p.Lines) != 2 {
		t.Fatalf("party = %+v", p)
	}
	if l := p.Lines[0]; l.TargetNumber != "OLD-1" || l.TargetID != ids["OLD-1"] || l.AmountPaise != 600 || l.SourceNumber != "ADV-1" {
		t.Fatalf("first line = %+v, want 600 on OLD-1 from ADV-1", l)
	}
	if l := p.Lines[1]; l.TargetNumber != "NEW-2" || l.AmountPaise != 400 {
		t.Fatalf("second line = %+v, want 400 on NEW-2", l)
	}
	if n := r.ApplicationRows(t); n != 0 {
		t.Fatalf("a preview wrote %d applications", n)
	}

	x := r.F.AuthedJSON(t, http.MethodGet, hosttest.PurchaseImportPreviewPath(uuid.NewString()), r.Tok, nil)
	if x.Status != http.StatusNotFound || hosttest.ErrorCode(t, x.Body) != "import_not_found" {
		t.Fatalf("unknown import: %d %s, want 404 import_not_found", x.Status, x.Body)
	}
	x = r.F.AuthedJSON(t, http.MethodGet, hosttest.PurchaseImportPreviewPath("not-a-uuid"), r.Tok, nil)
	if x.Status != http.StatusBadRequest {
		t.Fatalf("bad id: %d %s, want 400", x.Status, x.Body)
	}
}

// The preview's 600 and 400 are written as two applications by the confirmer: the older bill owes nothing, the newer
// 400, the credit nothing. The same fingerprint again applies nothing (409 nothing_to_apply); a malformed one is 422.
func TestHTTP_PurchaseImportCredits_PreviewThenCommit(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	importID, ids := r.ImportedSupplier(t)
	fp := r.ImportPreview(t, importID).Fingerprint

	x := r.ImportConfirm(t, r.Tok, importID, uuid.NewString(), fp)
	r.F.WantStatus(t, "confirm", x, http.StatusOK)
	got := hosttest.DecodeInto[purchaseports.ApplyImportCreditsResponse](t, x.Body)
	if got.AppliedParties != 1 || got.Applications != 2 || got.AmountPaise != 1_000 || len(got.Skipped) != 0 {
		t.Fatalf("confirm = %s, want one supplier, two applications, 1,000", x.Body)
	}
	if o, n, c := r.OpeningOwes(t, ids["OLD-1"]), r.OpeningOwes(t, ids["NEW-2"]), r.OpeningOwes(t, ids["ADV-1"]); o != 0 || n != 400 || c != 0 {
		t.Fatalf("after the confirm OLD-1 owes %d, NEW-2 %d, ADV-1 %d; want 0, 400, 0", o, n, c)
	}
	if n := r.AuthoredBy(t, r.Reg.MembershipID, ""); n != 2 {
		t.Fatalf("applications authored by the confirmer = %d, want 2", n)
	}

	x = r.ImportConfirm(t, r.Tok, importID, uuid.NewString(), fp)
	if x.Status != http.StatusConflict || hosttest.ErrorCode(t, x.Body) != "nothing_to_apply" {
		t.Fatalf("second confirm: %d %s, want 409 nothing_to_apply", x.Status, x.Body)
	}
	if n := r.ApplicationRows(t); n != 2 {
		t.Fatalf("applications after the second confirm = %d, want 2", n)
	}
	x = r.ImportConfirm(t, r.Tok, importID, uuid.NewString(), "not-a-fingerprint")
	if x.Status != http.StatusUnprocessableEntity || hosttest.ErrorCode(t, x.Body) != "validation_failed" {
		t.Fatalf("malformed fingerprint: %d %s, want 422 validation_failed", x.Status, x.Body)
	}
	x = r.ImportConfirm(t, r.Tok, uuid.NewString(), uuid.NewString(), fp)
	if x.Status != http.StatusNotFound || hosttest.ErrorCode(t, x.Body) != "import_not_found" {
		t.Fatalf("unknown import: %d %s, want 404 import_not_found", x.Status, x.Body)
	}
}

// A confirm replayed under its X-Command-Id answers the stored 200 and writes once.
func TestHTTP_PurchaseImportCredits_ReplayWritesOnce(t *testing.T) {
	t.Parallel()
	// served through main's public chain: the X-Command-Id replay is its idempotency middleware's
	f, _ := hosttest.NewHTTPChainFixtureOf(t, nil, func(pool *pgxpool.Pool, _ host.IdentityWiring) (crmapp.Application, ordersapp.Application, []host.ServerOption) {
		return crmapp.Application{}, host.WireOrders(hosttest.DepsOf(pool, nil)), []host.ServerOption{host.WithPurchase(host.WirePurchase(hosttest.DepsOf(pool, time.Now)))}
	})
	r := hosttest.PurchaseRigOn(t, f)
	importID, _ := r.ImportedSupplier(t)
	fp := r.ImportPreview(t, importID).Fingerprint
	commandID := uuid.NewString()

	first := r.ImportConfirm(t, r.Tok, importID, commandID, fp)
	r.F.WantStatus(t, "confirm", first, http.StatusOK)
	again := r.ImportConfirm(t, r.Tok, importID, commandID, fp)
	r.F.WantStatus(t, "replay", again, http.StatusOK)
	if again.Header.Get("X-Idempotent-Replay") != "true" || string(again.Body) != string(first.Body) {
		t.Fatalf("replay: header %q body %s, want the first answer %s replayed", again.Header.Get("X-Idempotent-Replay"), again.Body, first.Body)
	}
	if n := r.ApplicationRows(t); n != 2 {
		t.Fatalf("applications after the replay = %d, want 2", n)
	}
}

// A payment against one of the import's bills after the preview moves the supplier: the confirm skips and lists it as
// changed, writes nothing, and a fresh preview proposes it afresh.
func TestHTTP_PurchaseImportCredits_AMovedSupplierIsSkippedThenProposedAfresh(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	importID, ids := r.ImportedSupplier(t)
	fp := r.ImportPreview(t, importID).Fingerprint

	r.Pay(t, 300, purchaseports.ApplicationLineDto{TargetKind: "opening", TargetID: ids["NEW-2"], AmountPaise: 300})

	x := r.ImportConfirm(t, r.Tok, importID, uuid.NewString(), fp)
	r.F.WantStatus(t, "confirm", x, http.StatusOK)
	got := hosttest.DecodeInto[purchaseports.ApplyImportCreditsResponse](t, x.Body)
	if got.AppliedParties != 0 || len(got.Skipped) != 1 || got.Skipped[0].PartyID != r.SupplierID || got.Skipped[0].Reason != "changed" {
		t.Fatalf("confirm = %s, want the supplier skipped as changed", x.Body)
	}
	if n := r.ApplicationRows(t); n != 1 {
		t.Fatalf("applications = %d, want only the payment's own", n)
	}
	again := r.ImportPreview(t, importID)
	if len(again.Parties) != 1 || again.Totals.AmountPaise != 1_000 || again.Fingerprint == fp {
		t.Fatalf("fresh preview = %+v, want the supplier proposed afresh on a new fingerprint", again)
	}
}

// LeadKart staff confirm inside an impersonation session: the applications are the operator's, with no member.
func TestHTTP_PurchaseImportCredits_OperatorAuthor(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	importID, _ := r.ImportedSupplier(t)
	p := permission.IdentityPermissions
	opPerson := uuid.NewString()
	opTok := hosttest.MintOperatorJWTExact(t, r.F, opPerson, []string{p.Platform.ImpersonationManage, p.Platform.TenantsView}, false)
	sess := r.F.AuthedJSON(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", opTok,
		identityports.CreateImpersonationSessionRequest{TargetTenantID: r.Reg.TenantID, Reason: "apply the import's credits", DurationMinutes: 30})
	r.F.WantStatus(t, "create session", sess, http.StatusCreated)
	session := hosttest.DecodeInto[identityports.CreateImpersonationSessionResponse](t, sess.Body)

	x := r.F.AuthedJSON(t, http.MethodGet, hosttest.PurchaseImportPreviewPath(importID), session.AccessToken, nil)
	r.F.WantStatus(t, "operator preview", x, http.StatusOK)
	fp := hosttest.DecodeInto[purchaseports.ImportCreditPreviewDto](t, x.Body).Fingerprint
	x = r.ImportConfirm(t, session.AccessToken, importID, uuid.NewString(), fp)
	r.F.WantStatus(t, "operator confirm", x, http.StatusOK)
	if n := r.AuthoredBy(t, "", opPerson); n != 2 {
		t.Fatalf("applications by the operator with no member = %d, want 2", n)
	}
}

// A payment against the import's newer bill races the confirm for the supplier's money lock: whichever commits first,
// the other waits (never a deadlock or a 5xx), the confirm either applies the supplier or skips it as changed, no bill
// owes below zero and the credit is never overdrawn.
func TestHTTP_PurchaseImportCredits_ARacingPaymentNeverOverdrawsTheCredit(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	importID, ids := r.ImportedSupplier(t)
	fp := r.ImportPreview(t, importID).Fingerprint

	var wg sync.WaitGroup
	var confirm, payment hosttest.HttpResp
	wg.Add(2)
	go func() {
		defer wg.Done()
		confirm = r.ImportConfirm(t, r.Tok, importID, uuid.NewString(), fp)
	}()
	go func() {
		defer wg.Done()
		payment = r.F.AuthedJSON(t, http.MethodPost, hosttest.PurchaseBase+"/payments", r.Tok, purchaseports.PaymentRequest{SupplierID: r.SupplierID, AmountPaise: 800,
			Method: "neft", Reference: "UTR-" + uuid.NewString()[:8], PaidOn: hosttest.PurchaseToday(),
			Applications: []purchaseports.ApplicationLineDto{{TargetKind: "opening", TargetID: ids["NEW-2"], AmountPaise: 800}}})
	}()
	wg.Wait()

	if payment.Status != http.StatusCreated && payment.Status != http.StatusConflict {
		t.Fatalf("payment: %d %s, want 201, or 409 when the confirm took part of the bill first", payment.Status, payment.Body)
	}
	r.F.WantStatus(t, "confirm", confirm, http.StatusOK)
	got := hosttest.DecodeInto[purchaseports.ApplyImportCreditsResponse](t, confirm.Body)
	switch {
	case got.AppliedParties == 1 && len(got.Skipped) == 0:
		if payment.Status != http.StatusConflict {
			t.Fatalf("the confirm applied the supplier and the payment was %d, want 409: the bill had no 800 left", payment.Status)
		}
	case got.AppliedParties == 0 && len(got.Skipped) == 1 && got.Skipped[0].Reason == "changed":
		if payment.Status != http.StatusCreated {
			t.Fatalf("the confirm skipped the supplier as changed but the payment was %d, want 201", payment.Status)
		}
	default:
		t.Fatalf("confirm = %s with payment %d: neither applied nor changed", confirm.Body, payment.Status)
	}
	for _, number := range []string{"OLD-1", "NEW-2"} {
		if owes := r.OpeningOwes(t, ids[number]); owes < 0 {
			t.Fatalf("%s owes %d: overpaid", number, owes)
		}
	}
	if owes := r.OpeningOwes(t, ids["ADV-1"]); owes < -1000 || owes > 0 {
		t.Fatalf("the credit stands at %d, want within -1000..0", owes)
	}
}

// A big import is confirmed in as many answers as its time budget needs, each applying exactly what the person saw:
// following next_fingerprint until nothing remains applies every supplier once. The durations are logged.
func TestHTTP_PurchaseImportCredits_ABigImportConfirmsToTheEnd(t *testing.T) {
	t.Parallel()
	const suppliers = 327
	r := hosttest.NewPurchaseRig(t)
	importID := uuid.NewString()
	sup := r.SeedBigImport(t, importID, suppliers)

	start := time.Now()
	fp := r.ImportPreview(t, importID).Fingerprint
	t.Logf("preview of %d suppliers: %s", suppliers, time.Since(start).Round(time.Millisecond))
	applied, answers := 0, 0
	for fp != "" {
		start = time.Now()
		x := r.ImportConfirm(t, r.Tok, importID, uuid.NewString(), fp)
		r.F.WantStatus(t, "confirm", x, http.StatusOK)
		res := hosttest.DecodeInto[purchaseports.ApplyImportCreditsResponse](t, x.Body)
		t.Logf("confirm %d: applied %d, remaining %d in %s", answers+1, res.AppliedParties, res.RemainingParties, time.Since(start).Round(time.Millisecond))
		if len(res.Skipped) != 0 || res.AppliedParties+res.RemainingParties == 0 {
			t.Fatalf("confirm applied %d, remaining %d, skipped %d, want progress and nobody skipped", res.AppliedParties, res.RemainingParties, len(res.Skipped))
		}
		applied += res.AppliedParties
		fp = res.NextFingerprint
		if answers++; answers > suppliers {
			t.Fatal("the confirms made no progress")
		}
	}
	if applied != suppliers {
		t.Fatalf("applied %d suppliers over %d answers, want %d", applied, answers, suppliers)
	}
	n := 0
	for _, id := range sup {
		n += len(r.AuthorsOf(t, id))
	}
	if n != suppliers*2 {
		t.Fatalf("applications = %d, want %d", n, suppliers*2)
	}
}

// I3 on a real database: one credit of 101.00 against 101 bills of 1.00 is applied, never skipped.
func TestHTTP_PurchaseImportCredits_ACreditAgainst101BillsIsApplied(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	importID := uuid.NewString()
	tid := tenancy.ID(r.Reg.TenantID)
	var os []*openingpayable.OpeningPayable
	add := func(kind openingpayable.Kind, number string, open int64) {
		o, err := openingpayable.New(openingpayable.NewInput{ID: openingpayable.ID(uuid.NewString()), TenantID: tid, SupplierID: r.SupplierID, Kind: kind,
			Number: number, BillDate: hosttest.PurchaseDay().AddDate(0, -2, 0), TermsDays: 30, OpenPaise: open, ImportID: importID,
			Actor: memberid.ID(r.Reg.MembershipID), Now: time.Now().UTC()})
		if err != nil {
			t.Fatal(err)
		}
		os = append(os, o)
	}
	add(openingpayable.KindDifference, "", -101)
	for i := 0; i < 101; i++ {
		add(openingpayable.KindBill, "B-"+strconv.Itoa(1000+i), 1)
	}
	if err := purchaseadapters.NewOpeningPayableRepository(r.F.Pool, pg.NewTransactor(r.F.Pool)).AddMany(t.Context(), tid, os); err != nil {
		t.Fatal(err)
	}
	fp := r.ImportPreview(t, importID).Fingerprint
	x := r.ImportConfirm(t, r.Tok, importID, uuid.NewString(), fp)
	r.F.WantStatus(t, "confirm", x, http.StatusOK)
	res := hosttest.DecodeInto[purchaseports.ApplyImportCreditsResponse](t, x.Body)
	if res.AppliedParties != 1 || res.Applications != 101 || res.AmountPaise != 101 || len(res.Skipped) != 0 {
		t.Fatalf("confirm = %s, want the supplier applied with 101 entries", x.Body)
	}
	if n := r.ApplicationRows(t); n != 101 {
		t.Fatalf("applications = %d, want 101", n)
	}
}

// N3: a credit of 101.00 against 101 bills is two batches (100 lines, then 1). The test makes the SECOND batch's insert
// fail with a trigger it creates as the schema owner (no production hook): nothing of the first batch remains (no
// application, no moved balance, no event), the supplier is listed failed, and once the fault is gone the same
// fingerprint applies the supplier in full.
func TestHTTP_PurchaseImportCredits_AFailedSecondBatchLeavesNothingOfTheFirst(t *testing.T) {
	t.Parallel()
	r := hosttest.NewPurchaseRig(t)
	importID := uuid.NewString()
	tid := tenancy.ID(r.Reg.TenantID)
	first := hosttest.PurchaseDay().AddDate(0, -6, 0)
	var os []*openingpayable.OpeningPayable
	var lastBill string
	add := func(kind openingpayable.Kind, number string, open int64, on time.Time) {
		o, err := openingpayable.New(openingpayable.NewInput{ID: openingpayable.ID(uuid.NewString()), TenantID: tid, SupplierID: r.SupplierID, Kind: kind,
			Number: number, BillDate: on, TermsDays: 30, OpenPaise: open, ImportID: importID, Actor: memberid.ID(r.Reg.MembershipID), Now: time.Now().UTC()})
		if err != nil {
			t.Fatal(err)
		}
		os = append(os, o)
		lastBill = o.ID().String()
	}
	add(openingpayable.KindDifference, "", -101, hosttest.PurchaseDay().AddDate(0, -1, 0))
	for i := 0; i < 101; i++ { // the bill dates ascend: the last bill is the youngest and so the one line of the second batch
		add(openingpayable.KindBill, "B-"+strconv.Itoa(1000+i), 1, first.AddDate(0, 0, i))
	}
	if err := purchaseadapters.NewOpeningPayableRepository(r.F.Pool, pg.NewTransactor(r.F.Pool)).AddMany(t.Context(), tid, os); err != nil {
		t.Fatal(err)
	}
	fp := r.ImportPreview(t, importID).Fingerprint

	openingIDs := make([]string, len(os))
	for i, o := range os {
		openingIDs[i] = o.ID().String()
	}
	outstanding := func() (sum int64) {
		t.Helper()
		if err := pg.NewTransactor(r.F.Pool).WithinTxPgxTenant(t.Context(), tenancy.ID(r.Reg.TenantID), func(ctx context.Context, tx pgx.Tx) (err error) {
			sum, err = purchasetest.OutstandingOf(ctx, tx, tenancy.ID(r.Reg.TenantID), openingIDs)
			return err
		}); err != nil {
			t.Fatalf("sum the outstanding: %v", err)
		}
		return sum
	}
	balanceBefore := outstanding()
	applied := hosttest.CountWrittenEvents(t, r.F.Pool, "purchase.credit_applied.v1")
	hosttest.OwnerDo(t, r.F.Pool, func(conn *pgx.Conn) error {
		q := tsdb.New(conn)
		for _, err := range []error{q.CreateFailTargetsTable(t.Context()), q.CreateFailOnTargetFunction(t.Context()), q.CreateFailOnTargetTriggerPurchase(t.Context()), q.InsertFailTarget(t.Context(), &lastBill)} {
			if err != nil {
				return err
			}
		}
		return nil
	})
	x := r.ImportConfirm(t, r.Tok, importID, uuid.NewString(), fp)
	r.F.WantStatus(t, "confirm", x, http.StatusOK)
	res := hosttest.DecodeInto[purchaseports.ApplyImportCreditsResponse](t, x.Body)
	if res.AppliedParties != 0 || res.Applications != 0 || len(res.Skipped) != 1 || res.Skipped[0].PartyID != r.SupplierID || res.Skipped[0].Reason != "failed" {
		t.Fatalf("confirm = %s, want the supplier listed failed and nothing applied", x.Body)
	}
	if n := r.ApplicationRows(t); n != 0 {
		t.Fatalf("applications = %d after a failed second batch, want 0 (the first batch rolled back)", n)
	}
	if got := outstanding(); got != balanceBefore {
		t.Fatalf("outstanding moved from %d to %d, want unchanged", balanceBefore, got)
	}
	if got := applied(); got != 0 {
		t.Fatalf("%d credit events written, want none from the failed supplier", got)
	}

	hosttest.OwnerDo(t, r.F.Pool, func(conn *pgx.Conn) error {
		return tsdb.New(conn).ClearFailTargets(t.Context())
	})
	x = r.ImportConfirm(t, r.Tok, importID, uuid.NewString(), fp)
	r.F.WantStatus(t, "confirm after the fault", x, http.StatusOK)
	res = hosttest.DecodeInto[purchaseports.ApplyImportCreditsResponse](t, x.Body)
	if res.AppliedParties != 1 || res.Applications != 101 || len(res.Skipped) != 0 {
		t.Fatalf("confirm after the fault = %s, want the supplier applied", x.Body)
	}
	if got := applied(); got != 2 {
		t.Fatalf("%d credit events written by the good run, want 2 (one per batch)", got)
	}
}
