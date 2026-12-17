package command_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
)

func (b *creditBooks) reverseApplication() command.ReverseCreditApplicationHandler {
	return command.NewReverseCreditApplicationHandler(fakeUoW{}, b.money, b.apps, b.balances, b.receipts, fakeTerms{days: 30, offset: 330}, now,
		func() creditapplication.ID { return creditapplication.ID(uuid.NewString()) })
}

// applied applies amount of a stored receipt of 10,000 to a new opening bill of the customer and returns the receipt and
// the application.
func (b *creditBooks) applied(t *testing.T, amount int64) (*receipt.Receipt, *creditapplication.Application) {
	t.Helper()
	r := b.storedReceipt(t, b.lead, nil)
	target := b.doc(creditapplication.TargetOpening, b.lead, 50_000)
	_, err := b.applyCredit().Handle(t.Context(), b.applyCmd(creditapplication.SourceReceipt, r.ID().String(), openingLine(target, amount)))
	require.NoError(t, err)
	live, err := b.apps.ListLiveBySource(t.Context(), b.tid, r.ID().String())
	require.NoError(t, err)
	require.Len(t, live, 1)
	return r, live[0]
}

// An application undone puts both sides back (plan 1's shape, F7): the receipt gets its money on account again, and a
// reversal naming the application, with the reason, the author and the business day, is added (the repository's insert
// makes the target owe again). The customer's money lock is the one lock; the answer names the source.
func TestReverseCreditApplication_PutsBothSidesBack(t *testing.T) {
	t.Parallel()
	b := newCreditBooks()
	r, app := b.applied(t, 6_000)
	require.EqualValues(t, 4_000, r.OnAccountPaise())
	b.money.locked = nil

	got, err := b.reverseApplication().Handle(t.Context(), command.ReverseCreditApplicationCommand{TenantID: b.tid, Author: b.author,
		ApplicationID: app.ID(), Reason: "wrong bill"})
	require.NoError(t, err)
	require.Equal(t, command.SourceRef{Kind: creditapplication.SourceReceipt, ID: r.ID().String()}, got)
	require.Equal(t, []string{b.lead}, b.money.locked)
	require.EqualValues(t, 10_000, r.OnAccountPaise(), "the money is on account again")

	stored, err := b.apps.GetByID(t.Context(), b.tid, app.ID())
	require.NoError(t, err)
	require.NotEmpty(t, stored.ReversedByID())
	rev, err := b.apps.GetByID(t.Context(), b.tid, stored.ReversedByID())
	require.NoError(t, err)
	require.Equal(t, app.ID(), rev.ReversesID())
	require.Equal(t, app.TargetID(), rev.TargetID())
	require.EqualValues(t, 6_000, rev.AmountPaise())
	require.Equal(t, "wrong bill", rev.Reason())
	require.Equal(t, b.author, rev.Author())
	require.Equal(t, businessDay, rev.AppliedOn())
	live, err := b.apps.ListLiveBySource(t.Context(), b.tid, r.ID().String())
	require.NoError(t, err)
	require.Empty(t, live)
}

// A reversal that cannot be written writes nothing and moves nothing: a reversal is never reversed, an application is
// reversed once (also when the first reversal committed while this one waited: the unique key is the backstop), a
// reason is required, and an application that is not there is not found, refused before any lock.
func TestReverseCreditApplication_Refusals(t *testing.T) {
	t.Parallel()
	b := newCreditBooks()
	r, app := b.applied(t, 6_000)
	_, err := b.reverseApplication().Handle(t.Context(), command.ReverseCreditApplicationCommand{TenantID: b.tid, Author: b.author,
		ApplicationID: app.ID(), Reason: "wrong bill"})
	require.NoError(t, err)
	stored, err := b.apps.GetByID(t.Context(), b.tid, app.ID())
	require.NoError(t, err)
	reversal := stored.ReversedByID()

	_, again := b.applied(t, 1_000)
	for _, c := range []struct {
		name    string
		id      creditapplication.ID
		reason  string
		wantErr error
		locked  bool
	}{
		{"the reversal itself", reversal, "undo", creditapplication.ErrNotReversible, true},
		{"reversed already", app.ID(), "again", creditapplication.ErrAlreadyReversed, true},
		{"a blank reason", again.ID(), "  ", creditapplication.ErrInvalid, true},
		{"not there", creditapplication.ID(uuid.NewString()), "x", creditapplication.ErrNotFound, false},
	} {
		// arch-test:serial — the cases share one set of books (the reversal and the reversed application are its rows)
		t.Run(c.name, func(t *testing.T) {
			b.money.locked = nil
			rows, onAccount := len(b.apps.Rows), r.OnAccountPaise()
			_, err := b.reverseApplication().Handle(t.Context(), command.ReverseCreditApplicationCommand{TenantID: b.tid, Author: b.author,
				ApplicationID: c.id, Reason: c.reason})
			require.ErrorIs(t, err, c.wantErr)
			require.Len(t, b.apps.Rows, rows, "nothing written")
			require.Equal(t, onAccount, r.OnAccountPaise(), "nothing moved")
			require.Equal(t, c.locked, len(b.money.locked) > 0)
		})
	}
}

// countingApps counts the batches a handler offers the applications' repository.
type countingApps struct {
	creditapplication.Repository
	adds int
}

func (c *countingApps) Add(ctx context.Context, b *creditapplication.Batch) error {
	c.adds++
	return c.Repository.Add(ctx, b)
}

// F7: a reversal reads the application again under the customer's money lock. Another reversal of it commits while this
// one waits for the lock: the re-read finds it reversed and refuses already_reversed before anything is written, so the
// receipt's money is not given back twice and no reversal reaches the unique key. The receipt has two applications, so
// its own bound (never more back than was applied) cannot catch a second give-back: only the re-read does.
func TestReverseCreditApplication_ReadsTheApplicationAgainUnderTheLock(t *testing.T) {
	t.Parallel()
	b := newCreditBooks()
	r := b.storedReceipt(t, b.lead, nil)
	x, y := b.doc(creditapplication.TargetOpening, b.lead, 50_000), b.doc(creditapplication.TargetOpening, b.lead, 50_000)
	_, err := b.applyCredit().Handle(t.Context(), b.applyCmd(creditapplication.SourceReceipt, r.ID().String(), openingLine(x, 3_000), openingLine(y, 3_000)))
	require.NoError(t, err)
	live, err := b.apps.ListLiveBySource(t.Context(), b.tid, r.ID().String())
	require.NoError(t, err)
	require.Len(t, live, 2)
	cmd := command.ReverseCreditApplicationCommand{TenantID: b.tid, Author: b.author, ApplicationID: live[0].ID(), Reason: "wrong bill"}
	apps := &countingApps{Repository: b.apps}
	lock := &hookedLock{fakeMoneyLock: &fakeMoneyLock{}, then: func() {
		_, err := b.reverseApplication().Handle(t.Context(), cmd) // the racing reversal commits first
		require.NoError(t, err)
	}}

	_, err = command.NewReverseCreditApplicationHandler(fakeUoW{}, lock, apps, b.balances, b.receipts, fakeTerms{days: 30, offset: 330}, now,
		func() creditapplication.ID { return creditapplication.ID(uuid.NewString()) }).Handle(t.Context(), cmd)
	require.ErrorIs(t, err, creditapplication.ErrAlreadyReversed)
	require.Zero(t, apps.adds, "refused on the re-read, before the unique key could answer")
	require.EqualValues(t, 7_000, r.OnAccountPaise(), "the money came back once")
}
