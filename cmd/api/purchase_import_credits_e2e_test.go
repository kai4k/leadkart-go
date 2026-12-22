//go:build integration

// arch-test:no-timeout-needed — newE2EFixture → startWiredPostgresForHTTP uses context.WithTimeout(90s) internally;
// every request carries t.Context().
//
// arch-test:no-synctest — HTTP round trips and Postgres on the real clock.
//
// arch-test:raw-sql-reason — the proofs count the rows of purchase.credit_applications as the database owner: a
// preview writes nothing, a confirm writes its applications once.

// Apply credit 3 through the real server, the purchase side: an import's credits applied oldest first for every
// supplier, the preview and the confirmation.

package main

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	identityports "github.com/leadkart/leadkart-go/internal/identity/ports"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
	purchaseadapters "github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
	purchaseports "github.com/leadkart/leadkart-go/internal/purchase/ports"
	"github.com/leadkart/leadkart-go/internal/purchase/purchasetest"
)

func purchaseImportPreviewPath(importID string) string {
	return "/api/v1/purchase/imports/" + importID + "/credit-application-proposals"
}

func purchaseImportApplyPath(importID string) string {
	return "/api/v1/purchase/imports/" + importID + "/credit-applications"
}

// importedSupplier posts, as one import, the supplier's opening difference credit of 10.00 and bills of 6.00 (older) and
// 8.00; it returns the import id and the opening ids by number.
func (r purchaseRig) importedSupplier(t *testing.T) (importID string, ids map[string]string) {
	t.Helper()
	importID = uuid.NewString()
	ids = map[string]string{}
	tid := tenant.ID(r.reg.TenantID)
	add := func(kind openingpayable.Kind, open int64, number string, monthsAgo, terms int) {
		o, err := openingpayable.New(openingpayable.NewInput{ID: openingpayable.ID(uuid.NewString()), TenantID: tid, SupplierID: r.supplierID,
			Kind: kind, Number: number, BillDate: purchaseDay().AddDate(0, -monthsAgo, 0), TermsDays: terms, OpenPaise: open, ImportID: importID,
			Actor: membership.ID(r.reg.MembershipID), Now: time.Now().UTC()})
		if err != nil {
			t.Fatal(err)
		}
		if err := purchaseadapters.NewOpeningPayableRepository(r.f.Pool, pg.NewTransactor(r.f.Pool)).
			AddMany(t.Context(), tid, []*openingpayable.OpeningPayable{o}); err != nil {
			t.Fatalf("post the opening %s: %v", number, err)
		}
		ids[number] = o.ID().String()
	}
	add(openingpayable.KindBill, 600, "OLD-1", 3, 30)
	add(openingpayable.KindBill, 800, "NEW-2", 2, 30)
	add(openingpayable.KindOnAccount, -1000, "ADV-1", 1, 0)
	return importID, ids
}

func (r purchaseRig) importPreview(t *testing.T, importID string) purchaseports.ImportCreditPreviewDto {
	t.Helper()
	x := r.f.authedJSON(t, http.MethodGet, purchaseImportPreviewPath(importID), r.tok, nil)
	r.f.wantStatus(t, "preview", x, http.StatusOK)
	return decodeInto[purchaseports.ImportCreditPreviewDto](t, x.body)
}

func (r purchaseRig) importConfirm(t *testing.T, tok, importID, commandID, fingerprint string) httpResp {
	t.Helper()
	return r.f.doWithHeaders(t, http.MethodPost, purchaseImportApplyPath(importID), tok, purchaseports.ApplyImportCreditsRequest{Fingerprint: fingerprint},
		map[string]string{"X-Command-Id": commandID})
}

func (r purchaseRig) openingOwes(t *testing.T, id string) int64 {
	t.Helper()
	return int64(num(r.get(t, "/opening-payables/"+id), "outstanding_paise"))
}

// authors lists who wrote each of the company's credit applications.
func (r purchaseRig) authors(t *testing.T) []purchasetest.ApplicationAuthors {
	t.Helper()
	return r.authorsOf(t, r.supplierID)
}

// authorsOf is authors for one supplier.
func (r purchaseRig) authorsOf(t *testing.T, supplierID string) []purchasetest.ApplicationAuthors {
	t.Helper()
	var out []purchasetest.ApplicationAuthors
	if err := pg.NewTransactor(r.f.Pool).WithinTxPgxTenant(t.Context(), r.reg.TenantID, func(ctx context.Context, tx pgx.Tx) (err error) {
		out, err = purchasetest.CreditApplicationAuthors(ctx, tx, tenant.ID(r.reg.TenantID), supplierID)
		return err
	}); err != nil {
		t.Fatalf("list the applications: %v", err)
	}
	return out
}

func (r purchaseRig) applicationRows(t *testing.T) int { t.Helper(); return len(r.authors(t)) }

// authoredBy counts the applications by the member (operator "") or by the operator with no member.
func (r purchaseRig) authoredBy(t *testing.T, member, operator string) (n int) {
	t.Helper()
	for _, a := range r.authors(t) {
		if member != "" && a.CreatedBy == member || member == "" && a.CreatedBy == "" && a.OperatorPerson == operator {
			n++
		}
	}
	return n
}

// The import's credit of 1,000 and bills of 600 (older) and 800 propose lines of 600 and 400, named by the documents'
// numbers; an unknown import is 404 import_not_found and an id that is no UUID 400; nothing is written.
func TestE2E_PurchaseImportCreditPreview(t *testing.T) {
	t.Parallel()
	r := newPurchaseRig(t)
	importID, ids := r.importedSupplier(t)

	got := r.importPreview(t, importID)
	if got.Fingerprint == "" || got.Totals.Parties != 1 || got.Totals.Credits != 1 || got.Totals.BillsSettled != 2 || got.Totals.AmountPaise != 1_000 ||
		got.Totals.CreditLeftPaise != 0 || len(got.Parties) != 1 {
		t.Fatalf("preview = %+v", got)
	}
	p := got.Parties[0]
	if p.PartyID != r.supplierID || p.PartyName == "" || p.AmountPaise != 1_000 || len(p.Lines) != 2 {
		t.Fatalf("party = %+v", p)
	}
	if l := p.Lines[0]; l.TargetNumber != "OLD-1" || l.TargetID != ids["OLD-1"] || l.AmountPaise != 600 || l.SourceNumber != "ADV-1" {
		t.Fatalf("first line = %+v, want 600 on OLD-1 from ADV-1", l)
	}
	if l := p.Lines[1]; l.TargetNumber != "NEW-2" || l.AmountPaise != 400 {
		t.Fatalf("second line = %+v, want 400 on NEW-2", l)
	}
	if n := r.applicationRows(t); n != 0 {
		t.Fatalf("a preview wrote %d applications", n)
	}

	x := r.f.authedJSON(t, http.MethodGet, purchaseImportPreviewPath(uuid.NewString()), r.tok, nil)
	if x.status != http.StatusNotFound || errorCode(t, x.body) != "import_not_found" {
		t.Fatalf("unknown import: %d %s, want 404 import_not_found", x.status, x.body)
	}
	x = r.f.authedJSON(t, http.MethodGet, purchaseImportPreviewPath("not-a-uuid"), r.tok, nil)
	if x.status != http.StatusBadRequest {
		t.Fatalf("bad id: %d %s, want 400", x.status, x.body)
	}
}

// The preview's 600 and 400 are written as two applications by the confirmer: the older bill owes nothing, the newer
// 400, the credit nothing. The same fingerprint again applies nothing (409 nothing_to_apply); a malformed one is 422.
func TestE2E_PurchaseImportCredits_PreviewThenCommit(t *testing.T) {
	t.Parallel()
	r := newPurchaseRig(t)
	importID, ids := r.importedSupplier(t)
	fp := r.importPreview(t, importID).Fingerprint

	x := r.importConfirm(t, r.tok, importID, uuid.NewString(), fp)
	r.f.wantStatus(t, "confirm", x, http.StatusOK)
	got := decodeInto[purchaseports.ApplyImportCreditsResponse](t, x.body)
	if got.AppliedParties != 1 || got.Applications != 2 || got.AmountPaise != 1_000 || len(got.Skipped) != 0 {
		t.Fatalf("confirm = %s, want one supplier, two applications, 1,000", x.body)
	}
	if o, n, c := r.openingOwes(t, ids["OLD-1"]), r.openingOwes(t, ids["NEW-2"]), r.openingOwes(t, ids["ADV-1"]); o != 0 || n != 400 || c != 0 {
		t.Fatalf("after the confirm OLD-1 owes %d, NEW-2 %d, ADV-1 %d; want 0, 400, 0", o, n, c)
	}
	if n := r.authoredBy(t, r.reg.MembershipID, ""); n != 2 {
		t.Fatalf("applications authored by the confirmer = %d, want 2", n)
	}

	x = r.importConfirm(t, r.tok, importID, uuid.NewString(), fp)
	if x.status != http.StatusConflict || errorCode(t, x.body) != "nothing_to_apply" {
		t.Fatalf("second confirm: %d %s, want 409 nothing_to_apply", x.status, x.body)
	}
	if n := r.applicationRows(t); n != 2 {
		t.Fatalf("applications after the second confirm = %d, want 2", n)
	}
	x = r.importConfirm(t, r.tok, importID, uuid.NewString(), "not-a-fingerprint")
	if x.status != http.StatusUnprocessableEntity || errorCode(t, x.body) != "validation_failed" {
		t.Fatalf("malformed fingerprint: %d %s, want 422 validation_failed", x.status, x.body)
	}
	x = r.importConfirm(t, r.tok, uuid.NewString(), uuid.NewString(), fp)
	if x.status != http.StatusNotFound || errorCode(t, x.body) != "import_not_found" {
		t.Fatalf("unknown import: %d %s, want 404 import_not_found", x.status, x.body)
	}
}

// A confirm replayed under its X-Command-Id answers the stored 200 and writes once.
func TestE2E_PurchaseImportCredits_ReplayWritesOnce(t *testing.T) {
	t.Parallel()
	// served through main's public chain: the X-Command-Id replay is its idempotency middleware's
	f, _ := newE2EChainFixtureOf(t, nil, func(pool *pgxpool.Pool, _ identityWiring) (crmapp.Application, ordersapp.Application, []serverOption) {
		return crmapp.Application{}, wireOrders(depsOf(pool, nil)), []serverOption{withPurchase(wirePurchase(depsOf(pool, time.Now)))}
	})
	r := purchaseRigOn(t, f)
	importID, _ := r.importedSupplier(t)
	fp := r.importPreview(t, importID).Fingerprint
	commandID := uuid.NewString()

	first := r.importConfirm(t, r.tok, importID, commandID, fp)
	r.f.wantStatus(t, "confirm", first, http.StatusOK)
	again := r.importConfirm(t, r.tok, importID, commandID, fp)
	r.f.wantStatus(t, "replay", again, http.StatusOK)
	if again.header.Get("X-Idempotent-Replay") != "true" || string(again.body) != string(first.body) {
		t.Fatalf("replay: header %q body %s, want the first answer %s replayed", again.header.Get("X-Idempotent-Replay"), again.body, first.body)
	}
	if n := r.applicationRows(t); n != 2 {
		t.Fatalf("applications after the replay = %d, want 2", n)
	}
}

// A payment against one of the import's bills after the preview moves the supplier: the confirm skips and lists it as
// changed, writes nothing, and a fresh preview proposes it afresh.
func TestE2E_PurchaseImportCredits_AMovedSupplierIsSkippedThenProposedAfresh(t *testing.T) {
	t.Parallel()
	r := newPurchaseRig(t)
	importID, ids := r.importedSupplier(t)
	fp := r.importPreview(t, importID).Fingerprint

	r.pay(t, 300, purchaseports.ApplicationLineDto{TargetKind: "opening", TargetID: ids["NEW-2"], AmountPaise: 300})

	x := r.importConfirm(t, r.tok, importID, uuid.NewString(), fp)
	r.f.wantStatus(t, "confirm", x, http.StatusOK)
	got := decodeInto[purchaseports.ApplyImportCreditsResponse](t, x.body)
	if got.AppliedParties != 0 || len(got.Skipped) != 1 || got.Skipped[0].PartyID != r.supplierID || got.Skipped[0].Reason != "changed" {
		t.Fatalf("confirm = %s, want the supplier skipped as changed", x.body)
	}
	if n := r.applicationRows(t); n != 1 {
		t.Fatalf("applications = %d, want only the payment's own", n)
	}
	again := r.importPreview(t, importID)
	if len(again.Parties) != 1 || again.Totals.AmountPaise != 1_000 || again.Fingerprint == fp {
		t.Fatalf("fresh preview = %+v, want the supplier proposed afresh on a new fingerprint", again)
	}
}

// LeadKart staff confirm inside an impersonation session: the applications are the operator's, with no member.
func TestE2E_PurchaseImportCredits_OperatorAuthor(t *testing.T) {
	t.Parallel()
	r := newPurchaseRig(t)
	importID, _ := r.importedSupplier(t)
	p := permission.IdentityPermissions
	opPerson := uuid.NewString()
	opTok := mintOperatorJWTExact(t, r.f, opPerson, []string{p.Platform.ImpersonationManage, p.Platform.TenantsView}, false)
	sess := r.f.authedJSON(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", opTok,
		identityports.CreateImpersonationSessionRequest{TargetTenantID: r.reg.TenantID, Reason: "apply the import's credits", DurationMinutes: 30})
	r.f.wantStatus(t, "create session", sess, http.StatusCreated)
	session := decodeInto[identityports.CreateImpersonationSessionResponse](t, sess.body)

	x := r.f.authedJSON(t, http.MethodGet, purchaseImportPreviewPath(importID), session.AccessToken, nil)
	r.f.wantStatus(t, "operator preview", x, http.StatusOK)
	fp := decodeInto[purchaseports.ImportCreditPreviewDto](t, x.body).Fingerprint
	x = r.importConfirm(t, session.AccessToken, importID, uuid.NewString(), fp)
	r.f.wantStatus(t, "operator confirm", x, http.StatusOK)
	if n := r.authoredBy(t, "", opPerson); n != 2 {
		t.Fatalf("applications by the operator with no member = %d, want 2", n)
	}
}

// A payment against the import's newer bill races the confirm for the supplier's money lock: whichever commits first,
// the other waits (never a deadlock or a 5xx), the confirm either applies the supplier or skips it as changed, no bill
// owes below zero and the credit is never overdrawn.
func TestE2E_PurchaseImportCredits_ARacingPaymentNeverOverdrawsTheCredit(t *testing.T) {
	t.Parallel()
	r := newPurchaseRig(t)
	importID, ids := r.importedSupplier(t)
	fp := r.importPreview(t, importID).Fingerprint

	var wg sync.WaitGroup
	var confirm, payment httpResp
	wg.Add(2)
	go func() {
		defer wg.Done()
		confirm = r.importConfirm(t, r.tok, importID, uuid.NewString(), fp)
	}()
	go func() {
		defer wg.Done()
		payment = r.f.authedJSON(t, http.MethodPost, purchaseBase+"/payments", r.tok, purchaseports.PaymentRequest{SupplierID: r.supplierID, AmountPaise: 800,
			Method: "neft", Reference: "UTR-" + uuid.NewString()[:8], PaidOn: purchaseToday(),
			Applications: []purchaseports.ApplicationLineDto{{TargetKind: "opening", TargetID: ids["NEW-2"], AmountPaise: 800}}})
	}()
	wg.Wait()

	if payment.status != http.StatusCreated && payment.status != http.StatusConflict {
		t.Fatalf("payment: %d %s, want 201, or 409 when the confirm took part of the bill first", payment.status, payment.body)
	}
	r.f.wantStatus(t, "confirm", confirm, http.StatusOK)
	got := decodeInto[purchaseports.ApplyImportCreditsResponse](t, confirm.body)
	switch {
	case got.AppliedParties == 1 && len(got.Skipped) == 0:
		if payment.status != http.StatusConflict {
			t.Fatalf("the confirm applied the supplier and the payment was %d, want 409: the bill had no 800 left", payment.status)
		}
	case got.AppliedParties == 0 && len(got.Skipped) == 1 && got.Skipped[0].Reason == "changed":
		if payment.status != http.StatusCreated {
			t.Fatalf("the confirm skipped the supplier as changed but the payment was %d, want 201", payment.status)
		}
	default:
		t.Fatalf("confirm = %s with payment %d: neither applied nor changed", confirm.body, payment.status)
	}
	for _, number := range []string{"OLD-1", "NEW-2"} {
		if owes := r.openingOwes(t, ids[number]); owes < 0 {
			t.Fatalf("%s owes %d: overpaid", number, owes)
		}
	}
	if owes := r.openingOwes(t, ids["ADV-1"]); owes < -1000 || owes > 0 {
		t.Fatalf("the credit stands at %d, want within -1000..0", owes)
	}
}

// seedBigImport posts one import of n suppliers: per supplier an on-account payment of 10.00 and two bills of 6.00. The
// suppliers are real; the openings are written as the schema owner (the confirm, not the import, is under test).
func (r purchaseRig) seedBigImport(t *testing.T, importID string, n int) (supplierIDs []string) {
	t.Helper()
	tid := tenant.ID(r.reg.TenantID)
	repo := purchaseadapters.NewSupplierRepository(r.f.Pool, pg.NewTransactor(r.f.Pool))
	sup := make([]string, n)
	for i := range sup {
		s, err := supplier.New(supplier.NewInput{ID: supplier.ID(uuid.NewString()), TenantID: tid, Actor: membership.ID(r.reg.MembershipID),
			Details: supplier.Details{Name: "Carton Co " + strconv.Itoa(i), Kind: supplier.KindPacking, StateCode: "29", PaymentTermsDays: 30}, Now: time.Now().UTC()})
		if err != nil {
			t.Fatal(err)
		}
		if err := repo.Add(t.Context(), s); err != nil {
			t.Fatalf("add supplier %d: %v", i, err)
		}
		sup[i] = s.ID().String()
	}
	// per supplier: an on-account credit of 10.00 and two bills of 6.00, as the schema owner's old
	// generate_series wrote them (the confirm, not the import, is under test)
	today := time.Now().UTC()
	rows := make([]purchasetest.OpeningRow, 0, n*3)
	for g := 0; g < n*3; g++ {
		m := g % 3
		row := purchasetest.OpeningRow{ID: purchasetest.NewOpeningID(), SupplierID: sup[g/3], Kind: "bill", Number: "B-" + strconv.Itoa(g),
			BillDate: today.AddDate(0, 0, -200+m), TermsDays: 30, OpenPaise: 600}
		row.DueOn = row.BillDate.AddDate(0, 0, 30)
		if m == 0 {
			row.Kind, row.Number, row.TermsDays, row.OpenPaise, row.DueOn = "on_account", "OA-"+strconv.Itoa(g), 0, -1000, row.BillDate
		}
		rows = append(rows, row)
	}
	if err := pg.NewTransactor(r.f.Pool).WithinTxPgxTenant(t.Context(), r.reg.TenantID, func(ctx context.Context, tx pgx.Tx) error {
		return purchasetest.InsertOpeningPayables(ctx, tx, tenant.ID(r.reg.TenantID), importID, r.reg.MembershipID, rows)
	}); err != nil {
		t.Fatalf("seed the openings: %v", err)
	}
	return sup
}

// A big import is confirmed in as many answers as its time budget needs, each applying exactly what the person saw:
// following next_fingerprint until nothing remains applies every supplier once. The durations are logged.
func TestE2E_PurchaseImportCredits_ABigImportConfirmsToTheEnd(t *testing.T) {
	t.Parallel()
	const suppliers = 327
	r := newPurchaseRig(t)
	importID := uuid.NewString()
	sup := r.seedBigImport(t, importID, suppliers)

	start := time.Now()
	fp := r.importPreview(t, importID).Fingerprint
	t.Logf("preview of %d suppliers: %s", suppliers, time.Since(start).Round(time.Millisecond))
	applied, answers := 0, 0
	for fp != "" {
		start = time.Now()
		x := r.importConfirm(t, r.tok, importID, uuid.NewString(), fp)
		r.f.wantStatus(t, "confirm", x, http.StatusOK)
		res := decodeInto[purchaseports.ApplyImportCreditsResponse](t, x.body)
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
		n += len(r.authorsOf(t, id))
	}
	if n != suppliers*2 {
		t.Fatalf("applications = %d, want %d", n, suppliers*2)
	}
}

// I3 on a real database: one credit of 101.00 against 101 bills of 1.00 is applied, never skipped.
func TestE2E_PurchaseImportCredits_ACreditAgainst101BillsIsApplied(t *testing.T) {
	t.Parallel()
	r := newPurchaseRig(t)
	importID := uuid.NewString()
	tid := tenant.ID(r.reg.TenantID)
	var os []*openingpayable.OpeningPayable
	add := func(kind openingpayable.Kind, number string, open int64) {
		o, err := openingpayable.New(openingpayable.NewInput{ID: openingpayable.ID(uuid.NewString()), TenantID: tid, SupplierID: r.supplierID, Kind: kind,
			Number: number, BillDate: purchaseDay().AddDate(0, -2, 0), TermsDays: 30, OpenPaise: open, ImportID: importID,
			Actor: membership.ID(r.reg.MembershipID), Now: time.Now().UTC()})
		if err != nil {
			t.Fatal(err)
		}
		os = append(os, o)
	}
	add(openingpayable.KindDifference, "", -101)
	for i := 0; i < 101; i++ {
		add(openingpayable.KindBill, "B-"+strconv.Itoa(1000+i), 1)
	}
	if err := purchaseadapters.NewOpeningPayableRepository(r.f.Pool, pg.NewTransactor(r.f.Pool)).AddMany(t.Context(), tid, os); err != nil {
		t.Fatal(err)
	}
	fp := r.importPreview(t, importID).Fingerprint
	x := r.importConfirm(t, r.tok, importID, uuid.NewString(), fp)
	r.f.wantStatus(t, "confirm", x, http.StatusOK)
	res := decodeInto[purchaseports.ApplyImportCreditsResponse](t, x.body)
	if res.AppliedParties != 1 || res.Applications != 101 || res.AmountPaise != 101 || len(res.Skipped) != 0 {
		t.Fatalf("confirm = %s, want the supplier applied with 101 entries", x.body)
	}
	if n := r.applicationRows(t); n != 101 {
		t.Fatalf("applications = %d, want 101", n)
	}
}

// N3: a credit of 101.00 against 101 bills is two batches (100 lines, then 1). The test makes the SECOND batch's insert
// fail with a trigger it creates as the schema owner (no production hook): nothing of the first batch remains (no
// application, no moved balance, no event), the supplier is listed failed, and once the fault is gone the same
// fingerprint applies the supplier in full.
func TestE2E_PurchaseImportCredits_AFailedSecondBatchLeavesNothingOfTheFirst(t *testing.T) {
	t.Parallel()
	r := newPurchaseRig(t)
	importID := uuid.NewString()
	tid := tenant.ID(r.reg.TenantID)
	first := purchaseDay().AddDate(0, -6, 0)
	var os []*openingpayable.OpeningPayable
	var lastBill string
	add := func(kind openingpayable.Kind, number string, open int64, on time.Time) {
		o, err := openingpayable.New(openingpayable.NewInput{ID: openingpayable.ID(uuid.NewString()), TenantID: tid, SupplierID: r.supplierID, Kind: kind,
			Number: number, BillDate: on, TermsDays: 30, OpenPaise: open, ImportID: importID, Actor: membership.ID(r.reg.MembershipID), Now: time.Now().UTC()})
		if err != nil {
			t.Fatal(err)
		}
		os = append(os, o)
		lastBill = o.ID().String()
	}
	add(openingpayable.KindDifference, "", -101, purchaseDay().AddDate(0, -1, 0))
	for i := 0; i < 101; i++ { // the bill dates ascend: the last bill is the youngest and so the one line of the second batch
		add(openingpayable.KindBill, "B-"+strconv.Itoa(1000+i), 1, first.AddDate(0, 0, i))
	}
	if err := purchaseadapters.NewOpeningPayableRepository(r.f.Pool, pg.NewTransactor(r.f.Pool)).AddMany(t.Context(), tid, os); err != nil {
		t.Fatal(err)
	}
	fp := r.importPreview(t, importID).Fingerprint

	openingIDs := make([]string, len(os))
	for i, o := range os {
		openingIDs[i] = o.ID().String()
	}
	outstanding := func() (sum int64) {
		t.Helper()
		if err := pg.NewTransactor(r.f.Pool).WithinTxPgxTenant(t.Context(), r.reg.TenantID, func(ctx context.Context, tx pgx.Tx) (err error) {
			sum, err = purchasetest.OutstandingOf(ctx, tx, tenant.ID(r.reg.TenantID), openingIDs)
			return err
		}); err != nil {
			t.Fatalf("sum the outstanding: %v", err)
		}
		return sum
	}
	balanceBefore := outstanding()
	applied := countWrittenEvents(t, r.f.Pool, "purchase.credit_applied.v1")
	ownerDo(t, r.f.Pool, func(conn *pgx.Conn) error {
		_, err := conn.Exec(t.Context(), `CREATE FUNCTION public.zz_fail_second_batch_p() RETURNS trigger LANGUAGE plpgsql AS $f$
			BEGIN IF NEW.target_id::text = '`+lastBill+`' THEN RAISE EXCEPTION 'test: the second batch fails'; END IF; RETURN NEW; END $f$;
			CREATE TRIGGER zz_fail_second_batch_p BEFORE INSERT ON purchase.credit_applications FOR EACH ROW EXECUTE FUNCTION public.zz_fail_second_batch_p()`)
		return err
	})
	x := r.importConfirm(t, r.tok, importID, uuid.NewString(), fp)
	r.f.wantStatus(t, "confirm", x, http.StatusOK)
	res := decodeInto[purchaseports.ApplyImportCreditsResponse](t, x.body)
	if res.AppliedParties != 0 || res.Applications != 0 || len(res.Skipped) != 1 || res.Skipped[0].PartyID != r.supplierID || res.Skipped[0].Reason != "failed" {
		t.Fatalf("confirm = %s, want the supplier listed failed and nothing applied", x.body)
	}
	if n := r.applicationRows(t); n != 0 {
		t.Fatalf("applications = %d after a failed second batch, want 0 (the first batch rolled back)", n)
	}
	if got := outstanding(); got != balanceBefore {
		t.Fatalf("outstanding moved from %d to %d, want unchanged", balanceBefore, got)
	}
	if got := applied(); got != 0 {
		t.Fatalf("%d credit events written, want none from the failed supplier", got)
	}

	ownerDo(t, r.f.Pool, func(conn *pgx.Conn) error {
		_, err := conn.Exec(t.Context(), `DROP TRIGGER zz_fail_second_batch_p ON purchase.credit_applications; DROP FUNCTION public.zz_fail_second_batch_p()`)
		return err
	})
	x = r.importConfirm(t, r.tok, importID, uuid.NewString(), fp)
	r.f.wantStatus(t, "confirm after the fault", x, http.StatusOK)
	res = decodeInto[purchaseports.ApplyImportCreditsResponse](t, x.body)
	if res.AppliedParties != 1 || res.Applications != 101 || len(res.Skipped) != 0 {
		t.Fatalf("confirm after the fault = %s, want the supplier applied", x.body)
	}
	if got := applied(); got != 2 {
		t.Fatalf("%d credit events written by the good run, want 2 (one per batch)", got)
	}
}
