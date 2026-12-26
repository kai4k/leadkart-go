package command_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
)

// storeImportReader reads the import's documents from the fake store of opening payables, as the adapter reads the
// table, and remembers whether the supplier's money lock was held when a supplier was read.
type storeImportReader struct {
	w             *world
	lockedAtParty map[string]bool
	unlockedReads int
	unknown       bool
	// underLock replaces what a supplier read under its lock answers (a payment that committed while the confirm queued)
	underLock map[string][]settlement.ImportDocument
}

func (r *storeImportReader) docs(importID, supplier string) []settlement.ImportDocument {
	var out []settlement.ImportDocument
	for _, o := range r.w.openings.Store {
		if o.ImportID() != importID || (supplier != "" && o.SupplierID() != supplier) {
			continue
		}
		owes := o.OutstandingPaise()
		if owes < 0 || (o.Kind() != openingpayable.KindOnAccount && owes >= 1) {
			out = append(out, settlement.ImportDocument{PartyID: o.SupplierID(), ID: o.ID().String(), Number: o.Number(),
				MayTakeCredit: o.Kind() != openingpayable.KindOnAccount, BillDate: o.BillDate(), DueOn: o.DueOn(), OutstandingPaise: owes})
		}
	}
	return out
}

func (r *storeImportReader) ImportDocuments(_ context.Context, _ tenancy.ID, importID string) ([]settlement.ImportDocument, error) {
	if r.unknown {
		return nil, settlement.ErrImportNotFound
	}
	r.unlockedReads++
	return r.docs(importID, ""), nil
}

func (r *storeImportReader) ImportPartyDocuments(_ context.Context, _ tenancy.ID, importID, supplier string) ([]settlement.ImportDocument, error) {
	if r.lockedAtParty == nil {
		r.lockedAtParty = map[string]bool{}
	}
	r.lockedAtParty[supplier] = slices.Contains(r.w.money.log.locks, "money "+supplier)
	if moved, ok := r.underLock[supplier]; ok {
		return moved, nil
	}
	return r.docs(importID, supplier), nil
}

type supplierNames map[string]string

func (n supplierNames) SupplierNames(_ context.Context, _ tenancy.ID, ids []string) (map[string]string, error) {
	out := map[string]string{}
	for _, id := range ids {
		out[id] = n[id]
	}
	return out, nil
}

// failingApps refuses the batch of one supplier.
type failingApps struct {
	creditapplication.Repository
	party string
}

func (f failingApps) Add(ctx context.Context, b *creditapplication.Batch) error {
	if b.Applications()[0].PartyID() == f.party {
		return errors.New("deadlock retries exhausted")
	}
	return f.Repository.Add(ctx, b)
}

type importWorld struct {
	*world
	imp      *storeImportReader
	importID string
	a, b     string
	credit   map[string]openingpayable.ID
}

// newImportWorld posts one import of supplier A (an advance of 1,000 and bills of 600 due first and 800) and supplier B
// (an advance of 300 and a bill of 500), dated before the business day.
func newImportWorld(t *testing.T) *importWorld {
	t.Helper()
	w := newWorld(t)
	iw := &importWorld{world: w, importID: newID(), a: newID(), b: newID(), credit: map[string]openingpayable.ID{}}
	iw.imp = &storeImportReader{w: w}
	iw.credit[iw.a] = iw.post(iw.a, openingpayable.KindDifference, -1_000, "2026-10-01")
	iw.post(iw.a, openingpayable.KindBill, 600, "2026-10-10")
	iw.post(iw.a, openingpayable.KindBill, 800, "2026-10-20")
	iw.credit[iw.b] = iw.post(iw.b, openingpayable.KindDifference, -300, "2026-10-02")
	iw.post(iw.b, openingpayable.KindBill, 500, "2026-10-12")
	return iw
}

func (iw *importWorld) post(sup string, kind openingpayable.Kind, open int64, on string) openingpayable.ID {
	iw.t.Helper()
	d, err := time.Parse(time.DateOnly, on)
	require.NoError(iw.t, err)
	number := ""
	if kind != openingpayable.KindDifference {
		number = "P-" + newID()[24:]
	}
	o, err := openingpayable.New(openingpayable.NewInput{ID: openingpayable.ID(newID()), TenantID: iw.tenantID, SupplierID: sup, Kind: kind, Number: number,
		BillDate: d, TermsDays: 30, OpenPaise: open, ImportID: iw.importID, Actor: iw.actor, Now: fixedNow})
	require.NoError(iw.t, err)
	require.NoError(iw.t, iw.openings.AddMany(iw.t.Context(), iw.tenantID, []*openingpayable.OpeningPayable{o}))
	return o.ID()
}

func (iw *importWorld) fingerprint() string {
	iw.t.Helper()
	p, err := settlement.ProposeImport(iw.imp.docs(iw.importID, ""), creditToday)
	require.NoError(iw.t, err)
	return p.Fingerprint
}

func (iw *importWorld) handler(apps creditapplication.Repository) command.ApplyImportCreditsHandler {
	return iw.handlerAt(apps, clock)
}

func (iw *importWorld) handlerAt(apps creditapplication.Repository, now func() time.Time) command.ApplyImportCreditsHandler {
	apply := command.NewApplyCreditHandler(iw.uow, iw.money, iw.parties, apps, iw.payments, iw.bills, iw.openings, iw.notes, now, newAppID)
	return command.NewApplyImportCreditsHandler(apply, iw.imp, supplierNames{iw.a: "Cipla Depot", iw.b: "Sun Traders"}, slog.New(slog.DiscardHandler))
}

func (iw *importWorld) cmd(fp string) command.ApplyImportCreditsCommand {
	return command.ApplyImportCreditsCommand{TenantID: iw.tenantID, ImportID: iw.importID, Fingerprint: fp,
		Author: creditapplication.Author{MembershipID: iw.actor}, Today: creditToday}
}

func (iw *importWorld) outstanding(id openingpayable.ID) int64 {
	iw.t.Helper()
	o, err := iw.openings.GetByID(iw.t.Context(), iw.tenantID, id)
	require.NoError(iw.t, err)
	return o.OutstandingPaise()
}

// Every supplier of the preview is applied in its own transaction under its own money lock, one batch per credit, by
// the confirmer: the credits give up what they spent, the bills owe what is left.
func TestPurchaseImportCredits_AppliesEverySupplier(t *testing.T) {
	t.Parallel()
	iw := newImportWorld(t)
	got, err := iw.handler(iw.apps).Handle(t.Context(), iw.cmd(iw.fingerprint()))
	require.NoError(t, err)
	require.Equal(t, command.ApplyImportCreditsResult{AppliedParties: 2, Applications: 3, AmountPaise: 1_300}, got)
	require.Equal(t, 2, iw.apps.Batches)
	require.Equal(t, int64(0), iw.outstanding(iw.credit[iw.a]), "A's advance spent")
	require.Equal(t, int64(0), iw.outstanding(iw.credit[iw.b]), "B's advance spent")
	for _, a := range iw.apps.Rows {
		require.Equal(t, creditapplication.SourceOpening, a.SourceKind())
		require.Equal(t, iw.actor, a.Author().MembershipID)
	}
	var moneyLocks []string
	for _, l := range iw.money.log.locks {
		if strings.HasPrefix(l, "money ") {
			moneyLocks = append(moneyLocks, strings.TrimPrefix(l, "money "))
		}
	}
	require.Len(t, moneyLocks, 2, "one money lock per supplier, never two in one transaction")
}

// A second confirm of the same fingerprint finds every credit spent: nothing to apply, nothing written twice.
func TestPurchaseImportCredits_SecondConfirmAppliesNothing(t *testing.T) {
	t.Parallel()
	iw := newImportWorld(t)
	fp := iw.fingerprint()
	_, err := iw.handler(iw.apps).Handle(t.Context(), iw.cmd(fp))
	require.NoError(t, err)
	rows := len(iw.apps.Rows)
	_, err = iw.handler(iw.apps).Handle(t.Context(), iw.cmd(fp))
	require.ErrorIs(t, err, settlement.ErrNothingToApply)
	require.Len(t, iw.apps.Rows, rows)
}

func TestPurchaseImportCredits_SeveralCreditsOneBatchEach(t *testing.T) {
	t.Parallel()
	iw := newImportWorld(t)
	second := iw.post(iw.a, openingpayable.KindBill, -900, "2026-10-05")
	// the supplier has a second advance: with 1,900 of credit against 1,400 of bills, both advances draw on the bills oldest first
	got, err := iw.handler(iw.apps).Handle(t.Context(), iw.cmd(iw.fingerprint()))
	require.NoError(t, err)
	require.Equal(t, 2, got.AppliedParties)
	require.Equal(t, 3, iw.apps.Batches, "one batch per credit: A's two advances and B's one")
	require.Equal(t, int64(0), iw.outstanding(iw.credit[iw.a]), "the older advance is spent first")
	require.Equal(t, int64(-500), iw.outstanding(second), "the second advance continues where the first stopped and keeps 500")
}

// A bill that moved after the preview leaves its supplier untouched and listed; the others are applied.
func TestPurchaseImportCredits_MovedSupplierIsSkipped(t *testing.T) {
	t.Parallel()
	iw := newImportWorld(t)
	fp := iw.fingerprint()
	for id, o := range iw.openings.Store { // B's bill was paid down by a payment
		if o.SupplierID() == iw.b && o.OutstandingPaise() > 0 {
			require.NoError(t, iw.openings.UpdateByID(t.Context(), iw.tenantID, id, func(o *openingpayable.OpeningPayable) (bool, error) {
				return true, o.ApplyPayment(100, fixedNow)
			}))
		}
	}
	got, err := iw.handler(iw.apps).Handle(t.Context(), iw.cmd(fp))
	require.NoError(t, err)
	require.Equal(t, 1, got.AppliedParties)
	require.Equal(t, []command.SkippedParty{{PartyID: iw.b, PartyName: "Sun Traders", Reason: "changed"}}, got.Skipped)
	require.Equal(t, int64(-300), iw.outstanding(iw.credit[iw.b]), "B's advance untouched")
}

// A supplier new since the preview is ignored, neither applied nor listed: the next preview offers it.
func TestPurchaseImportCredits_NewSupplierIsIgnored(t *testing.T) {
	t.Parallel()
	iw := newImportWorld(t)
	fp := iw.fingerprint()
	c := newID()
	iw.post(c, openingpayable.KindDifference, -50, "2026-10-02")
	iw.post(c, openingpayable.KindBill, 50, "2026-10-03")
	got, err := iw.handler(iw.apps).Handle(t.Context(), iw.cmd(fp))
	require.NoError(t, err)
	require.Equal(t, 2, got.AppliedParties)
	require.Empty(t, got.Skipped)
	require.NotContains(t, iw.money.log.locks, "money "+c)
}

// One supplier's write failing lists that supplier alone; the rest stand.
func TestPurchaseImportCredits_OneSupplierFailsAlone(t *testing.T) {
	t.Parallel()
	iw := newImportWorld(t)
	got, err := iw.handler(failingApps{Repository: iw.apps, party: iw.a}).Handle(t.Context(), iw.cmd(iw.fingerprint()))
	require.NoError(t, err)
	require.Equal(t, 1, got.AppliedParties)
	require.Equal(t, []command.SkippedParty{{PartyID: iw.a, PartyName: "Cipla Depot", Reason: "failed"}}, got.Skipped)
	require.Equal(t, int64(0), iw.outstanding(iw.credit[iw.b]))
}

// A document dated after the business day can never be applied against: it is left out of the proposal and the
// fingerprint, so a supplier whose only bill it is is neither offered nor listed, and the others are applied.
func TestPurchaseImportCredits_ADocumentAfterTheBusinessDayIsLeftOut(t *testing.T) {
	t.Parallel()
	iw := newImportWorld(t)
	for id, o := range iw.openings.Store { // B keeps its advance; its only bill is dated after the business day
		if o.SupplierID() == iw.b && o.OutstandingPaise() > 0 {
			delete(iw.openings.Store, id)
		}
	}
	iw.post(iw.b, openingpayable.KindBill, 40, "2026-12-05")
	got, err := iw.handler(iw.apps).Handle(t.Context(), iw.cmd(iw.fingerprint()))
	require.NoError(t, err)
	require.Equal(t, command.ApplyImportCreditsResult{AppliedParties: 1, Applications: 2, AmountPaise: 1_000}, got)
}

func TestPurchaseImportCredits_NothingToApplyAndInvalidFingerprintAndUnknownImport(t *testing.T) {
	t.Parallel()
	iw := newImportWorld(t)
	fp := iw.fingerprint()
	for _, bad := range []string{"", "v2.AAAA", "v1.!!"} {
		_, err := iw.handler(iw.apps).Handle(t.Context(), iw.cmd(bad))
		require.ErrorIs(t, err, settlement.ErrInvalidFingerprint, bad)
		fe, ok := fieldcheck.Of(err)
		require.True(t, ok)
		require.Equal(t, "fingerprint", fe.Field)
	}
	require.Zero(t, iw.imp.unlockedReads)
	iw.imp.unknown = true
	_, err := iw.handler(iw.apps).Handle(t.Context(), iw.cmd(fp))
	require.ErrorIs(t, err, settlement.ErrImportNotFound)

	empty := newImportWorld(t)
	for id, o := range empty.openings.Store {
		if o.OutstandingPaise() > 0 {
			delete(empty.openings.Store, id)
		}
	}
	_, err = empty.handler(empty.apps).Handle(t.Context(), empty.cmd(empty.fingerprint()))
	require.ErrorIs(t, err, settlement.ErrNothingToApply)
	require.Empty(t, empty.money.log.locks, "no lock for a command that applies nothing")
}

// The supplier's money lock is taken before the supplier's documents are read, so a payment that queued on the lock
// is read as it stands once it commits.
func TestPurchaseImportCredits_TakesTheSupplierMoneyLockBeforeItReadsTheBalances(t *testing.T) {
	t.Parallel()
	iw := newImportWorld(t)
	_, err := iw.handler(iw.apps).Handle(t.Context(), iw.cmd(iw.fingerprint()))
	require.NoError(t, err)
	require.Equal(t, map[string]bool{iw.a: true, iw.b: true}, iw.imp.lockedAtParty)
}

// cancelAfterApps cancels the request once n batches are written, as the BFF's abort does.
type cancelAfterApps struct {
	creditapplication.Repository
	n      int
	added  int
	cancel context.CancelFunc
}

func (c *cancelAfterApps) Add(ctx context.Context, b *creditapplication.Batch) error {
	if err := c.Repository.Add(ctx, b); err != nil {
		return err
	}
	if c.added++; c.added == c.n {
		c.cancel()
	}
	return nil
}

func (iw *importWorld) lockedSuppliers() []string {
	var out []string
	for _, l := range iw.money.log.locks {
		if s, ok := strings.CutPrefix(l, "money "); ok {
			out = append(out, s)
		}
	}
	return out
}

// I1: a cut request is its context error, never a 200 for the part it did; the supplier already written stands.
func TestPurchaseImportCredits_ACancelledRequestIsAnErrorNotAnAnswer(t *testing.T) {
	t.Parallel()
	iw := newImportWorld(t)
	ctx, cancel := context.WithCancel(t.Context())
	_, err := iw.handler(&cancelAfterApps{Repository: iw.apps, n: 1, cancel: cancel}).Handle(ctx, iw.cmd(iw.fingerprint()))
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, iw.apps.Batches, "the first supplier stands")
	require.Len(t, iw.lockedSuppliers(), 1, "the second supplier was never started")
}

// I2: the run starts no new supplier after its time budget and hands the rest back as a fingerprint of what the person
// saw; confirming it applies exactly the rest.
func TestPurchaseImportCredits_TheBudgetLeavesTheRestToANextFingerprint(t *testing.T) {
	t.Parallel()
	iw := newImportWorld(t)
	fp := iw.fingerprint()
	at := fixedNow
	slow := func() time.Time { at = at.Add(4 * time.Second); return at }
	got, err := iw.handlerAt(iw.apps, slow).Handle(t.Context(), iw.cmd(fp))
	require.NoError(t, err)
	require.Equal(t, 1, got.AppliedParties)
	require.Equal(t, 1, got.Remaining)
	require.NotEmpty(t, got.NextFingerprint)
	require.Len(t, iw.lockedSuppliers(), 1)

	rest, err := iw.handler(iw.apps).Handle(t.Context(), iw.cmd(got.NextFingerprint))
	require.NoError(t, err)
	require.Equal(t, command.ApplyImportCreditsResult{AppliedParties: 1, Applications: 1, AmountPaise: 300}, rest)
	require.Len(t, iw.lockedSuppliers(), 2)
}

// I3: a credit against more than 100 bills is written as batches of at most 100 in the supplier's one transaction.
func TestPurchaseImportCredits_ACreditOfManyBillsIsSeveralBatches(t *testing.T) {
	t.Parallel()
	for _, bills := range []int{101, 250} {
		iw := newImportWorld(t)
		clear(iw.openings.Store)
		credit := iw.post(iw.a, openingpayable.KindDifference, -int64(bills), "2026-10-01")
		for i := 0; i < bills; i++ {
			iw.post(iw.a, openingpayable.KindBill, 1, "2026-10-10")
		}
		got, err := iw.handler(iw.apps).Handle(t.Context(), iw.cmd(iw.fingerprint()))
		require.NoError(t, err, bills)
		require.Equal(t, command.ApplyImportCreditsResult{AppliedParties: 1, Applications: bills, AmountPaise: int64(bills)}, got, bills)
		require.Equal(t, (bills+99)/100, iw.apps.Batches, bills)
		require.Equal(t, int64(0), iw.outstanding(credit))
		require.Len(t, iw.lockedSuppliers(), 1, "one lock for the supplier's batches")
		for _, e := range iw.apps.Events {
			if applied, ok := e.(creditapplication.Applied); ok {
				require.LessOrEqual(t, len(applied.Items), 100)
			}
		}
	}
}

// I4: a supplier in the preview that proposes nothing now (its only bill was paid) is listed changed, not dropped.
func TestPurchaseImportCredits_ASupplierWhoseProposalIsGoneIsListed(t *testing.T) {
	t.Parallel()
	iw := newImportWorld(t)
	fp := iw.fingerprint()
	for id, o := range iw.openings.Store { // B's only bill was paid in full
		if o.SupplierID() == iw.b && o.OutstandingPaise() > 0 {
			require.NoError(t, iw.openings.UpdateByID(t.Context(), iw.tenantID, id, func(o *openingpayable.OpeningPayable) (bool, error) {
				return true, o.ApplyPayment(o.OutstandingPaise(), fixedNow)
			}))
		}
	}
	got, err := iw.handler(iw.apps).Handle(t.Context(), iw.cmd(fp))
	require.NoError(t, err)
	require.Equal(t, 1, got.AppliedParties)
	require.Equal(t, []command.SkippedParty{{PartyID: iw.b, PartyName: "Sun Traders", Reason: "changed"}}, got.Skipped)
}

// M1: a payment that committed while the confirm queued on the supplier's lock is seen by the read under the lock: the
// digest check there, not the unlocked one, skips the supplier. The unlocked read here still shows the old state.
func TestPurchaseImportCredits_TheDigestUnderTheLockSkipsAMovedSupplier(t *testing.T) {
	t.Parallel()
	iw := newImportWorld(t)
	fp := iw.fingerprint()
	moved := iw.imp.docs(iw.importID, iw.a)
	for i := range moved {
		if moved[i].OutstandingPaise > 0 {
			moved[i].OutstandingPaise = 100
		}
	}
	iw.imp.underLock = map[string][]settlement.ImportDocument{iw.a: moved}
	got, err := iw.handler(iw.apps).Handle(t.Context(), iw.cmd(fp))
	require.NoError(t, err)
	require.Equal(t, 1, got.AppliedParties)
	require.Equal(t, []command.SkippedParty{{PartyID: iw.a, PartyName: "Cipla Depot", Reason: "changed"}}, got.Skipped)
	for _, a := range iw.apps.Rows {
		require.Equal(t, iw.b, a.PartyID(), "supplier A wrote nothing")
	}
}

// abortApps is the request cut while a supplier's batch is written: the write fails with the context's error.
type abortApps struct {
	creditapplication.Repository
	party  string
	cancel context.CancelFunc
}

func (a abortApps) Add(ctx context.Context, b *creditapplication.Batch) error {
	if b.Applications()[0].PartyID() == a.party {
		a.cancel()
		return context.Canceled
	}
	return a.Repository.Add(ctx, b)
}

// N1: the request cut while the LAST supplier is written is the context error, not a 200 listing it as failed.
func TestPurchaseImportCredits_ACutDuringTheLastSupplierIsAnError(t *testing.T) {
	t.Parallel()
	iw := newImportWorld(t)
	last := max(iw.a, iw.b) // parties are walked in id order
	ctx, cancel := context.WithCancel(t.Context())
	_, err := iw.handler(abortApps{Repository: iw.apps, party: last, cancel: cancel}).Handle(ctx, iw.cmd(iw.fingerprint()))
	require.ErrorIs(t, err, context.Canceled)
}

// A confirm is one transaction a supplier and takes no command claim: a run cut half way is sent again with the same
// fingerprint, the supplier already applied is skipped as changed and the rest are applied.
func TestPurchaseImportCredits_ResendFinishesTheRestAndAppliesNothingTwice(t *testing.T) {
	t.Parallel()
	iw := newImportWorld(t)
	fp := iw.fingerprint()
	ctx, cancel := context.WithCancel(t.Context())
	_, err := iw.handler(&cancelAfterApps{Repository: iw.apps, n: 1, cancel: cancel}).Handle(ctx, iw.cmd(fp))
	require.ErrorIs(t, err, context.Canceled)

	first, second := min(iw.a, iw.b), max(iw.a, iw.b) // parties are walked in id order
	got, err := iw.handler(iw.apps).Handle(t.Context(), iw.cmd(fp))
	require.NoError(t, err)
	require.Equal(t, 1, got.AppliedParties)
	require.Len(t, got.Skipped, 1)
	require.Equal(t, first, got.Skipped[0].PartyID)
	require.Equal(t, "changed", got.Skipped[0].Reason)
	require.Equal(t, int64(0), iw.outstanding(iw.credit[second]))
	require.Len(t, iw.apps.Rows, 3, "A's two lines once, B's one")
}
