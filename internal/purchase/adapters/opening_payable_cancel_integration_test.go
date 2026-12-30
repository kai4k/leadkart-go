//go:build integration

package adapters_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
)

func (b openingBooks) cancelOpening(id openingpayable.ID) error {
	h := command.NewCancelOpeningPayableHandler(b.tx, adapters.NewSupplierMoneyLock(purchasePool(b.t)), b.openings, time.Now)
	ctx, cancel := context.WithTimeout(b.t.Context(), 20*time.Second)
	defer cancel()
	return h.Handle(ctx, command.CancelOpeningPayableCommand{
		TenantID: b.tid, OpeningPayableID: id, Reason: "typed the wrong amount",
		Author: creditapplication.Author{MembershipID: b.actor},
	})
}

// A cancelled entry is kept as history, counts for nothing, and its bill number can be posted again.
func TestOpeningPayables_ACancelledEntryIsKeptAndCanBePostedAgain(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	id := b.post(b.supplier, "SB-1", "2026-05-10", 30_000)

	require.NoError(t, b.cancelOpening(id))

	got, err := b.openings.GetByID(t.Context(), b.tid, id)
	require.NoError(t, err)
	require.False(t, got.CancelledAt().IsZero())
	require.Equal(t, "typed the wrong amount", got.CancelReason())
	require.Equal(t, b.actor, got.CancelledBy())
	require.Zero(t, got.OutstandingPaise())
	require.Equal(t, int64(30_000), got.OpenPaise(), "the imported value stays")

	keyed, err := b.openings.ListIDsByKey(t.Context(), b.tid, []openingpayable.Key{got.Key()})
	require.NoError(t, err)
	require.Empty(t, keyed, "the cancelled entry no longer holds its number")

	again := b.post(b.supplier, "SB-1", "2026-05-10", 25_000)
	keyed, err = b.openings.ListIDsByKey(t.Context(), b.tid, []openingpayable.Key{got.Key()})
	require.NoError(t, err)
	require.Equal(t, map[openingpayable.Key]openingpayable.ID{got.Key(): again}, keyed)

	require.NoError(t, b.cancelOpening(id), "a repeated cancel changes nothing")
	after, err := b.openings.GetByID(t.Context(), b.tid, id)
	require.NoError(t, err)
	require.Equal(t, got.CancelledAt(), after.CancelledAt())
}

// The statement lists what was posted to the supplier's account; a cancelled entry was never owed.
func TestOpeningPayables_ACancelledEntryIsNotOnTheStatement(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	kept := b.post(b.supplier, "SB-1", "2026-05-10", 30_000)
	gone := b.post(b.supplier, "SB-2", "2026-05-11", 40_000)
	require.NoError(t, b.cancelOpening(gone))

	ledger, err := adapters.StatementReader{Reader: b.reader}.Statement(t.Context(), b.tid, b.supplier.String(), query.Page{PageSize: 50})

	require.NoError(t, err)
	require.Len(t, ledger.Items, 1)
	require.Equal(t, kept.String(), ledger.Items[0].DocID)
}

// Row-level security hides other companies' rows from a role that has not said it is the platform, so a
// rollback guard that looks first would find nothing and let the cancellations be dropped.
func TestOpeningPayables_TheRollbackGuardLooksAcrossCompanies(t *testing.T) {
	t.Parallel()
	sql, err := os.ReadFile("../../../migrations/20261231901003_purchase_opening_payable_cancel.sql")
	require.NoError(t, err)

	_, down, found := strings.Cut(string(sql), "-- +goose Down")
	require.True(t, found)
	before, _, found := strings.Cut(down, "FROM purchase.opening_payables WHERE cancelled_at IS NOT NULL")
	require.True(t, found, "the rollback must refuse while cancelled rows exist")
	require.Contains(t, before, "set_config('app.is_platform', 'true', true)")
}
