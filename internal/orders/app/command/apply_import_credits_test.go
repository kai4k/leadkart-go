package command_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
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

func (f *importReaderFake) ImportDocuments(context.Context, tenancy.ID, string) ([]settlement.ImportDocument, error) {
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

func (f *importReaderFake) ImportPartyDocuments(_ context.Context, _ tenancy.ID, _, party string) ([]settlement.ImportDocument, error) {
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
	apply := command.NewApplyCreditHandler(fakeUoW{}, ib.money, ib.receipts, apps, ib.balances, fakeTerms{days: 30, offset: 330}, now,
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
	require.Len(t, ib.apps.Events, ib.apps.Batches, "every batch leaves its event")
	require.Equal(t, map[string]bool{ib.a: true, ib.b: true}, ib.imp.lockedAtParty, "each customer is read under their money lock")
	for _, a := range ib.apps.Rows {
		require.Equal(t, creditapplication.SourceOpening, a.SourceKind())
		require.Equal(t, ib.author, a.Author())
		if a.PartyID() == ib.a {
			require.Equal(t, ib.credit[ib.a], a.SourceID())
			require.Equal(t, day("2026-04-20"), a.AppliedOn(), "the later of the credit's date and its latest target's")
		}
	}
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

// Every batch of a customer's credit is written, under the customer's one lock.
func TestApplyImportCredits_ACreditOfManyBillsIsSeveralBatches(t *testing.T) {
	t.Parallel()
	const bills = 101
	ib := newImportBooks()
	ib.imp.docs = map[string][]settlement.ImportDocument{}
	ib.put(ib.a, "OA-LUMP", -bills, "2026-04-01", "2026-04-01")
	for i := range bills {
		ib.put(ib.a, fmt.Sprintf("A-%d", i), 1, "2026-04-10", "2026-05-01")
	}
	got, err := ib.handler(ib.apps).Handle(t.Context(), ib.cmd(ib.fingerprint(t)))
	require.NoError(t, err)
	require.Equal(t, command.ApplyImportCreditsResult{AppliedParties: 1, Applications: bills, AmountPaise: bills}, got)
	require.Equal(t, 2, ib.apps.Batches)
	require.Len(t, ib.apps.Rows, bills)
	require.Equal(t, []string{ib.a}, ib.money.locked)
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

// cancelAfterFirst cuts the request once the first batch is written.
type cancelAfterFirst struct {
	creditapplication.Repository
	cancel context.CancelFunc
}

func (c cancelAfterFirst) Add(ctx context.Context, b *creditapplication.Batch) error {
	defer c.cancel()
	return c.Repository.Add(ctx, b)
}

// A confirm is one transaction a customer and takes no command claim: a run cut half way is sent again with the same
// fingerprint, the customer already applied is skipped as changed and the rest are applied.
func TestApplyImportCredits_ResendFinishesTheRestAndAppliesNothingTwice(t *testing.T) {
	t.Parallel()
	ib := newImportBooks()
	fp := ib.fingerprint(t)
	ctx, cancel := context.WithCancel(t.Context())
	_, err := ib.handler(cancelAfterFirst{ib.apps, cancel}).Handle(ctx, ib.cmd(fp))
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, ib.apps.Batches)
	// the import's documents answer what the written applications left of them
	for _, a := range ib.apps.Rows {
		for i := range ib.imp.docs[a.PartyID()] {
			switch d := &ib.imp.docs[a.PartyID()][i]; d.ID {
			case a.SourceID():
				d.OutstandingPaise += a.AmountPaise()
			case a.TargetID():
				d.OutstandingPaise -= a.AmountPaise()
			}
		}
	}

	got, err := ib.handler(ib.apps).Handle(t.Context(), ib.cmd(fp))
	require.NoError(t, err)
	require.Equal(t, 1, got.AppliedParties)
	require.Equal(t, int64(300), got.AmountPaise)
	require.Equal(t, []command.SkippedParty{{PartyID: ib.a, PartyName: "Gupta Medical", Reason: "changed"}}, got.Skipped)
	require.Len(t, ib.apps.Rows, 3, "A's two lines once, B's one")
}
