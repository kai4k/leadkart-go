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
	live, err := notes.ListLiveOfBill(ctx, b.tid, b.supplier.String(), owed.String())
	require.NoError(t, err)
	require.Len(t, live, 1)
	require.EqualValues(t, -37, live[0].RoundOff())
}
