package command_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
)

// importReaderFake is the import's documents by customer, read the way the adapter reads: ImportDocuments every
// customer unlocked, ImportPartyDocuments one customer, remembering whether that customer's money lock was held.
type importReaderFake struct {
	money          *fakeMoneyLock
	docs           map[string][]settlement.ImportDocument
	lockedAtParty  map[string]bool
	unlockedReads  int
	unknown        bool
	partyReadError error
	// underLock replaces what a customer read under its lock answers (a receipt that committed while the confirm queued)
	underLock map[string][]settlement.ImportDocument
}

func (f *importReaderFake) ImportDocuments(context.Context, tenant.ID, string) ([]settlement.ImportDocument, error) {
	if f.unknown {
		return nil, settlement.ErrImportNotFound
	}
	f.unlockedReads++
	var out []settlement.ImportDocument
	for _, d := range f.docs {
		out = append(out, d...)
	}
	return out, nil
}

func (f *importReaderFake) ImportPartyDocuments(_ context.Context, _ tenant.ID, _, party string) ([]settlement.ImportDocument, error) {
	if f.lockedAtParty == nil {
		f.lockedAtParty = map[string]bool{}
	}
	f.lockedAtParty[party] = len(f.money.locked) > 0 && f.money.locked[len(f.money.locked)-1] == party
	if moved, ok := f.underLock[party]; ok {
		return append([]settlement.ImportDocument(nil), moved...), f.partyReadError
	}
	return append([]settlement.ImportDocument(nil), f.docs[party]...), f.partyReadError
}

type namesFake map[string]string

func (n namesFake) Contacts(_ context.Context, _ tenancy.ID, ids []string) (map[string]leadcontact.Contact, error) {
	out := map[string]leadcontact.Contact{}
	for _, id := range ids {
		out[id] = leadcontact.Contact{Name: n[id]}
	}
	return out, nil
}

// failingApps refuses the batch of one customer.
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

type importBooks struct {
	*creditBooks
	imp    *importReaderFake
	a, b   string
	credit map[string]string // the credit's id by customer
	bills  map[string][]string
}

// newImportBooks has customer A (credit 1,000 of 2026-04-01; bills 600 due 2026-05-01 and 800 due 2026-06-01, dated
// 2026-04-10 and 2026-04-20) and customer B (credit 300; a bill of 500), both of one import.
func newImportBooks() *importBooks {
	cb := newCreditBooks()
	ib := &importBooks{creditBooks: cb, imp: &importReaderFake{money: cb.money, docs: map[string][]settlement.ImportDocument{}},
		a: "0190a000-0000-7000-8000-00000000000a", b: "0190a000-0000-7000-8000-00000000000b", credit: map[string]string{}, bills: map[string][]string{}}
	ib.credit[ib.a] = ib.put(ib.a, "OA-A", -1_000, "2026-04-01", "2026-04-01")
	ib.bills[ib.a] = []string{ib.put(ib.a, "A-1", 600, "2026-04-10", "2026-05-01"), ib.put(ib.a, "A-2", 800, "2026-04-20", "2026-06-01")}
	ib.credit[ib.b] = ib.put(ib.b, "OA-B", -300, "2026-04-02", "2026-04-02")
	ib.bills[ib.b] = []string{ib.put(ib.b, "B-1", 500, "2026-04-12", "2026-05-12")}
	return ib
}

// put stores an opening of the customer both as the import's document and as the balance the line check reads.
func (ib *importBooks) put(party, number string, owes int64, billDate, dueOn string) string {
	id := uuid.NewString()
	ib.imp.docs[party] = append(ib.imp.docs[party], settlement.ImportDocument{PartyID: party, ID: id, Number: number, MayTakeCredit: true,
		BillDate: day(billDate), DueOn: day(dueOn), OutstandingPaise: owes})
	ib.balances.Put(creditapplication.Balance{Ref: creditapplication.DocRef{Kind: creditapplication.TargetOpening, ID: id}, PartyID: party,
		DocumentDate: day(billDate), OutstandingPaise: owes})
	return id
}

func (ib *importBooks) all() []settlement.ImportDocument {
	var out []settlement.ImportDocument
	for _, d := range ib.imp.docs {
		out = append(out, d...)
	}
	return out
}

func (ib *importBooks) fingerprint(t *testing.T) string {
	t.Helper()
	p, err := settlement.ProposeImport(ib.all(), businessDay)
	require.NoError(t, err)
	return p.Fingerprint
}

func (ib *importBooks) handler(apps creditapplication.Repository) command.ApplyImportCreditsHandler {
	return ib.handlerAt(apps, now)
}

func (ib *importBooks) handlerAt(apps creditapplication.Repository, clock func() time.Time) command.ApplyImportCreditsHandler {
	apply := command.NewApplyCreditHandler(fakeUoW{}, ib.money, ib.receipts, apps, ib.balances, fakeTerms{days: 30, offset: 330}, clock,
		func() creditapplication.ID { return creditapplication.ID(uuid.NewString()) })
	return command.NewApplyImportCreditsHandler(apply, ib.imp, namesFake{ib.a: "Gupta Medical", ib.b: "Shah Pharma"}, slog.New(slog.DiscardHandler))
}

func (ib *importBooks) cmd(fp string) command.ApplyImportCreditsCommand {
	return command.ApplyImportCreditsCommand{TenantID: ib.tid, ImportID: uuid.NewString(), Fingerprint: fp, Author: ib.author}
}

// Every customer the preview proposed for is applied in its own transaction under its own money lock, one batch per
// credit, by the confirmer, on the later of the credit's and its latest target's date.
func TestApplyImportCredits_AppliesEveryParty(t *testing.T) {
	t.Parallel()
	ib := newImportBooks()
	got, err := ib.handler(ib.apps).Handle(t.Context(), ib.cmd(ib.fingerprint(t)))
	require.NoError(t, err)
	require.Equal(t, command.ApplyImportCreditsResult{AppliedParties: 2, Applications: 3, AmountPaise: 1_300}, got)
	require.Equal(t, 2, ib.apps.Batches, "one batch per credit")
	require.Equal(t, []string{ib.a, ib.b}, ib.money.locked, "one lock per customer, in party order")
	require.Len(t, ib.apps.Rows, 3)
	for _, a := range ib.apps.Rows {
		require.Equal(t, creditapplication.SourceOpening, a.SourceKind())
		require.Equal(t, ib.author, a.Author())
		if a.PartyID() == ib.a {
			require.Equal(t, ib.credit[ib.a], a.SourceID())
			require.Equal(t, day("2026-04-20"), a.AppliedOn(), "the later of the credit's date and its latest target's")
		}
	}
}

// The credit is spent oldest first, each credit continuing where the last stopped, a batch holding only its own lines.
func TestApplyImportCredits_SeveralCreditsOneBatchEach(t *testing.T) {
	t.Parallel()
	ib := newImportBooks()
	second := ib.put(ib.a, "OA-A2", -900, "2026-04-05", "2026-04-05")
	got, err := ib.handler(ib.apps).Handle(t.Context(), ib.cmd(ib.fingerprint(t)))
	require.NoError(t, err)
	require.Equal(t, 3, ib.apps.Batches)
	require.Equal(t, 2, got.AppliedParties)
	var fromSecond int
	for _, a := range ib.apps.Rows {
		if a.SourceID() == second {
			fromSecond++
		}
	}
	require.Positive(t, fromSecond)
}

// A bill that moved after the preview (a receipt recorded against it) leaves its customer untouched and listed; the
// others are applied.
func TestApplyImportCredits_MovedPartyIsSkipped(t *testing.T) {
	t.Parallel()
	ib := newImportBooks()
	fp := ib.fingerprint(t)
	ib.imp.docs[ib.b][1].OutstandingPaise = 100 // B's bill was paid down
	got, err := ib.handler(ib.apps).Handle(t.Context(), ib.cmd(fp))
	require.NoError(t, err)
	require.Equal(t, 1, got.AppliedParties)
	require.Equal(t, []command.SkippedParty{{PartyID: ib.b, PartyName: "Shah Pharma", Reason: "changed"}}, got.Skipped)
	for _, a := range ib.apps.Rows {
		require.Equal(t, ib.a, a.PartyID())
	}
}

// A customer new since the preview is ignored, neither applied (the fingerprint did not cover it) nor listed: the next
// preview offers it.
func TestApplyImportCredits_NewPartyIsIgnored(t *testing.T) {
	t.Parallel()
	ib := newImportBooks()
	fp := ib.fingerprint(t)
	c := "0190a000-0000-7000-8000-00000000000c"
	ib.credit[c] = ib.put(c, "OA-C", -50, "2026-04-02", "2026-04-02")
	ib.put(c, "C-1", 50, "2026-04-03", "2026-05-03")
	got, err := ib.handler(ib.apps).Handle(t.Context(), ib.cmd(fp))
	require.NoError(t, err)
	require.Equal(t, 2, got.AppliedParties)
	require.Empty(t, got.Skipped)
	require.NotContains(t, ib.money.locked, c)
}

// One customer's write failing rolls back and lists that customer alone; the rest stand.
func TestApplyImportCredits_OnePartyFailsAlone(t *testing.T) {
	t.Parallel()
	ib := newImportBooks()
	got, err := ib.handler(failingApps{Repository: ib.apps, party: ib.a}).Handle(t.Context(), ib.cmd(ib.fingerprint(t)))
	require.NoError(t, err)
	require.Equal(t, 1, got.AppliedParties)
	require.Equal(t, []command.SkippedParty{{PartyID: ib.a, PartyName: "Gupta Medical", Reason: "failed"}}, got.Skipped)
	require.Len(t, ib.apps.Rows, 1)
}

// A bill dated after the company's business day can never be applied against: it is left out of the proposal and of the
// fingerprint, so its customer (whose only bill it is) is not offered and not listed, and the others are applied.
func TestApplyImportCredits_ADocumentAfterTheBusinessDayIsLeftOut(t *testing.T) {
	t.Parallel()
	ib := newImportBooks()
	ib.imp.docs[ib.b] = ib.imp.docs[ib.b][:1] // B keeps its credit; its only bill is dated after the business day
	ib.put(ib.b, "B-FUTURE", 40, "2026-06-05", "2026-07-05")
	got, err := ib.handler(ib.apps).Handle(t.Context(), ib.cmd(ib.fingerprint(t)))
	require.NoError(t, err)
	require.Equal(t, command.ApplyImportCreditsResult{AppliedParties: 1, Applications: 2, AmountPaise: 1_000}, got)
}

func TestApplyImportCredits_NothingToApply(t *testing.T) {
	t.Parallel()
	ib := newImportBooks()
	delete(ib.imp.docs, ib.b)
	ib.imp.docs[ib.a] = ib.imp.docs[ib.a][:1] // a credit and no bill
	_, err := ib.handler(ib.apps).Handle(t.Context(), ib.cmd(ib.fingerprint(t)))
	require.ErrorIs(t, err, settlement.ErrNothingToApply)
	require.Zero(t, ib.apps.Batches)
	require.Empty(t, ib.money.locked, "no lock for a command that applies nothing")
}

func TestApplyImportCredits_InvalidFingerprint(t *testing.T) {
	t.Parallel()
	for _, fp := range []string{"", "v2.AAAA", "v1.!!"} {
		ib := newImportBooks()
		_, err := ib.handler(ib.apps).Handle(t.Context(), ib.cmd(fp))
		require.ErrorIs(t, err, settlement.ErrInvalidFingerprint, fp)
		fe, ok := fieldcheck.Of(err)
		require.True(t, ok, "a refusal of the body's fingerprint field")
		require.Equal(t, "fingerprint", fe.Field)
		require.Zero(t, ib.imp.unlockedReads, "nothing is read for a fingerprint this package did not make")
	}
}

func TestApplyImportCredits_UnknownImport(t *testing.T) {
	t.Parallel()
	ib := newImportBooks()
	fp := ib.fingerprint(t)
	ib.imp.unknown = true
	_, err := ib.handler(ib.apps).Handle(t.Context(), ib.cmd(fp))
	require.ErrorIs(t, err, settlement.ErrImportNotFound)
}

// A caller with a lead scope applies only its customers, on a fingerprint of those.
func TestApplyImportCredits_OnlyTheCallersLeads(t *testing.T) {
	t.Parallel()
	ib := newImportBooks()
	mine := settlement.InParties(ib.all(), []string{ib.a})
	p, err := settlement.ProposeImport(mine, businessDay)
	require.NoError(t, err)
	cmd := ib.cmd(p.Fingerprint)
	cmd.LeadIDs, cmd.RestrictLeads = []string{ib.a}, true
	got, err := ib.handler(ib.apps).Handle(t.Context(), cmd)
	require.NoError(t, err)
	require.Equal(t, command.ApplyImportCreditsResult{AppliedParties: 1, Applications: 2, AmountPaise: 1_000}, got)
	require.Equal(t, []string{ib.a}, ib.money.locked, "a customer outside the scope is never locked")
}

// The customer's money lock is taken before the customer's documents are read, so a receipt that queued on the lock
// is read as it stands once it commits.
func TestApplyImportCredits_TakesTheMoneyLockBeforeItReadsTheBalances(t *testing.T) {
	t.Parallel()
	ib := newImportBooks()
	_, err := ib.handler(ib.apps).Handle(t.Context(), ib.cmd(ib.fingerprint(t)))
	require.NoError(t, err)
	require.Equal(t, map[string]bool{ib.a: true, ib.b: true}, ib.imp.lockedAtParty)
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

// I1: a cut request is its context error, never a 200 for the part it did (that answer would be stored under the
// command id and replayed); the customer already written stands.
func TestApplyImportCredits_ACancelledRequestIsAnErrorNotAnAnswer(t *testing.T) {
	t.Parallel()
	ib := newImportBooks()
	ctx, cancel := context.WithCancel(t.Context())
	apps := &cancelAfterApps{Repository: ib.apps, n: 1, cancel: cancel} // customer A's one batch
	_, err := ib.handler(apps).Handle(ctx, ib.cmd(ib.fingerprint(t)))
	require.ErrorIs(t, err, context.Canceled)
	require.Len(t, ib.apps.Rows, 2, "customer A stands")
	require.Equal(t, []string{ib.a}, ib.money.locked, "customer B was never started")
}

// I2: the run starts no new customer after its time budget and hands the rest back as a fingerprint of what the person
// saw; confirming it applies exactly the rest.
func TestApplyImportCredits_TheBudgetLeavesTheRestToANextFingerprint(t *testing.T) {
	t.Parallel()
	ib := newImportBooks()
	fp := ib.fingerprint(t)
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	slow := func() time.Time { at = at.Add(4 * time.Second); return at }
	got, err := ib.handlerAt(ib.apps, slow).Handle(t.Context(), ib.cmd(fp))
	require.NoError(t, err)
	require.Equal(t, 1, got.AppliedParties)
	require.Equal(t, 1, got.Remaining)
	require.NotEmpty(t, got.NextFingerprint)
	require.Equal(t, []string{ib.a}, ib.money.locked, "the customer after the budget is not started")

	rest, err := ib.handler(ib.apps).Handle(t.Context(), ib.cmd(got.NextFingerprint))
	require.NoError(t, err)
	require.Equal(t, command.ApplyImportCreditsResult{AppliedParties: 1, Applications: 1, AmountPaise: 300}, rest)
	require.Equal(t, []string{ib.a, ib.b}, ib.money.locked)
}

// I3: a credit against more than 100 bills is written as batches of at most 100 in the customer's one transaction.
func TestApplyImportCredits_ACreditOfManyBillsIsSeveralBatches(t *testing.T) {
	t.Parallel()
	for _, bills := range []int{101, 250} {
		ib := newImportBooks()
		ib.imp.docs = map[string][]settlement.ImportDocument{}
		ib.put(ib.a, "OA-LUMP", -int64(bills), "2026-04-01", "2026-04-01")
		for i := 0; i < bills; i++ {
			ib.put(ib.a, "A-"+time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, i).Format("0102"), 1, "2026-04-10", day("2026-05-01").AddDate(0, 0, i).Format(time.DateOnly))
		}
		got, err := ib.handler(ib.apps).Handle(t.Context(), ib.cmd(ib.fingerprint(t)))
		require.NoError(t, err, bills)
		require.Equal(t, command.ApplyImportCreditsResult{AppliedParties: 1, Applications: bills, AmountPaise: int64(bills)}, got, bills)
		require.Equal(t, (bills+99)/100, ib.apps.Batches, bills)
		require.Len(t, ib.apps.Rows, bills)
		require.Equal(t, []string{ib.a}, ib.money.locked, "one lock for the customer's batches")
		for _, e := range ib.apps.Events {
			if applied, ok := e.(creditapplication.Applied); ok {
				require.LessOrEqual(t, len(applied.Items), 100)
			}
		}
	}
}

// I4: a customer in the preview that proposes nothing now (its only bill was paid) is listed changed, not dropped;
// every customer of the fingerprint is applied, skipped or remaining.
func TestApplyImportCredits_APartyWhoseProposalIsGoneIsListed(t *testing.T) {
	t.Parallel()
	ib := newImportBooks()
	fp := ib.fingerprint(t)
	ib.imp.docs[ib.b] = ib.imp.docs[ib.b][:1] // B's only bill was paid: just its credit is read now
	got, err := ib.handler(ib.apps).Handle(t.Context(), ib.cmd(fp))
	require.NoError(t, err)
	require.Equal(t, 1, got.AppliedParties)
	require.Equal(t, []command.SkippedParty{{PartyID: ib.b, PartyName: "Shah Pharma", Reason: "changed"}}, got.Skipped)
	require.Zero(t, got.Remaining)
}

// M1: a receipt that committed while the confirm queued on the customer's lock is seen by the read under the lock:
// the digest check there, not the unlocked one, skips the customer. The unlocked read here still shows the old state.
func TestApplyImportCredits_TheDigestUnderTheLockSkipsAMovedCustomer(t *testing.T) {
	t.Parallel()
	ib := newImportBooks()
	fp := ib.fingerprint(t)
	moved := append([]settlement.ImportDocument(nil), ib.imp.docs[ib.a]...)
	moved[2].OutstandingPaise = 100 // A's newer bill was paid down while the confirm queued
	ib.imp.underLock = map[string][]settlement.ImportDocument{ib.a: moved}
	got, err := ib.handler(ib.apps).Handle(t.Context(), ib.cmd(fp))
	require.NoError(t, err)
	require.Equal(t, 1, got.AppliedParties)
	require.Equal(t, []command.SkippedParty{{PartyID: ib.a, PartyName: "Gupta Medical", Reason: "changed"}}, got.Skipped)
	for _, a := range ib.apps.Rows {
		require.Equal(t, ib.b, a.PartyID(), "customer A wrote nothing")
	}
}

// M4: every batch leaves the event an ordinary application leaves (the write is the ordinary one), one per batch.
func TestApplyImportCredits_EveryBatchLeavesItsEvent(t *testing.T) {
	t.Parallel()
	ib := newImportBooks()
	_, err := ib.handler(ib.apps).Handle(t.Context(), ib.cmd(ib.fingerprint(t)))
	require.NoError(t, err)
	require.Len(t, ib.apps.Events, ib.apps.Batches)
	var items int
	for _, e := range ib.apps.Events {
		applied, ok := e.(creditapplication.Applied)
		require.True(t, ok)
		require.Equal(t, creditapplication.SourceOpening, applied.SourceKind)
		require.Equal(t, ib.tid, applied.TenantID)
		items += len(applied.Items)
	}
	require.Equal(t, 3, items)
}

// abortApps is the request cut while a customer's batch is written: the write fails with the context's error.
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

// N1: the request cut while the LAST customer is written is the context error, not a 200 listing it as failed.
func TestApplyImportCredits_ACutDuringTheLastCustomerIsAnError(t *testing.T) {
	t.Parallel()
	ib := newImportBooks()
	ctx, cancel := context.WithCancel(t.Context())
	_, err := ib.handler(abortApps{Repository: ib.apps, party: ib.b, cancel: cancel}).Handle(ctx, ib.cmd(ib.fingerprint(t)))
	require.ErrorIs(t, err, context.Canceled)
}
