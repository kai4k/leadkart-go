//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.
// arch-test:sql-contract — a debit note with a round-off passes the table's amount CHECK on real Postgres and reads back.

package adapters_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
)

// The round-off a note carries is written with it, inside the amount the table checks, and read back.
func TestDebitNoteRepo_RoundOffRoundTrips(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx := t.Context()
	notes := adapters.NewDebitNoteRepository(purchasePool(t), b.tx)
	owed := b.billOwing(1, 8_000)
	note, err := debitnote.New(debitnote.NewInput{ID: debitnote.ID(ids.NewV7().String()), TenantID: b.tid, NumberSeq: 1, Actor: b.actor,
		SupplierID: b.supplier.String(), BillID: owed.String(), Reason: debitnote.ReasonShort, RoundOffPaise: -37, Now: creditNow(),
		Lines: []debitnote.LineInput{{Description: "short supply", Qty: 2, RatePaise: 4_000, GSTRateBps: 0}}})
	require.NoError(t, err)
	require.NoError(t, b.underMoneyLock(b.supplier, func(ctx context.Context) error { return notes.Add(ctx, note) }))

	got, err := notes.GetByID(ctx, b.tid, note.ID())
	require.NoError(t, err)
	require.EqualValues(t, -37, got.RoundOff())
	require.EqualValues(t, 7_963, got.Amount())
	live, err := notes.ListLiveOfSupplier(ctx, b.tid, b.supplier.String())
	require.NoError(t, err)
	require.Len(t, live, 1)
	require.EqualValues(t, -37, live[0].RoundOff())
}

// A note of unbilled units carries no money, and a note on a paid bill keeps what the bill no longer owes;
// the table takes both and reads them back.
func TestDebitNoteRepo_NoMoneyAndOverTheBill(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx := t.Context()
	notes := adapters.NewDebitNoteRepository(purchasePool(t), b.tx)
	owed := b.billOwing(1, 8_000)
	add := func(seq int64, in debitnote.NewInput) *debitnote.DebitNote {
		in.ID, in.TenantID, in.NumberSeq, in.Actor, in.SupplierID, in.Now = debitnote.ID(ids.NewV7().String()), b.tid, seq, b.actor, b.supplier.String(), creditNow()
		note, err := debitnote.New(in)
		require.NoError(t, err)
		require.NoError(t, b.underMoneyLock(b.supplier, func(ctx context.Context) error { return notes.Add(ctx, note) }))
		got, err := notes.GetByID(ctx, b.tid, note.ID())
		require.NoError(t, err)
		return got
	}

	free := add(1, debitnote.NewInput{Reason: debitnote.ReasonDamaged,
		Lines: []debitnote.LineInput{{Description: "free units", ProductID: ids.NewV7().String(), BatchID: ids.NewV7().String(), Qty: 2}}})
	require.Zero(t, free.Amount())

	over := add(2, debitnote.NewInput{BillID: owed.String(), Reason: debitnote.ReasonShort, OverBillPaise: 3_000,
		Lines: []debitnote.LineInput{{Description: "short supply", Qty: 2, RatePaise: 4_000}}})
	require.EqualValues(t, 3_000, over.OverBillPaise())
}
