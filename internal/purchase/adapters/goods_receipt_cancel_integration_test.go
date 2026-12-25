//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.
// arch-test:sql-contract — the cancel columns round-trip, and a cancelled receipt frees its delivery keys, on real Postgres under RLS.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
)

// received posts a material-only receipt, which is received at once.
func (b openingBooks) received(repo *adapters.GoodsReceiptRepository, seq int64, ref string) *goodsreceipt.GoodsReceipt {
	b.t.Helper()
	g, err := goodsreceipt.New(goodsreceipt.NewInput{ID: goodsreceipt.ID(ids.NewV7().String()), TenantID: b.tid, NumberSeq: seq,
		Actor: b.actor, SupplierID: b.supplier.String(), SupplierRef: ref, ReceivedOn: time.Now().UTC().Truncate(24 * time.Hour),
		Now:   time.Now().UTC(),
		Lines: []goodsreceipt.LineInput{{Kind: goodsreceipt.LineMaterial, ItemID: ids.NewV7().String(), RatePaise: 100, ReceivedQty: 100}}})
	require.NoError(b.t, err)
	require.NoError(b.t, repo.Add(b.t.Context(), g))
	return g
}

func (b openingBooks) cancel(repo *adapters.GoodsReceiptRepository, id goodsreceipt.ID, step func(*goodsreceipt.GoodsReceipt) error) {
	b.t.Helper()
	require.NoError(b.t, repo.UpdateByID(b.t.Context(), b.tid, id, func(g *goodsreceipt.GoodsReceipt) (bool, error) {
		return true, step(g)
	}))
}

func TestGoodsReceiptRepository_CancellationRoundTrips(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	repo := adapters.NewGoodsReceiptRepository(purchasePool(t), b.tx)
	id := b.received(repo, 1, "DC-1").ID()
	at := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	attempt := ids.NewV7().String()

	var want goodsreceipt.Cancellation
	assertStored := func(status goodsreceipt.Status) {
		t.Helper()
		g, err := repo.GetByID(t.Context(), b.tid, id)
		require.NoError(t, err)
		require.Equal(t, status, g.Status())
		require.Empty(t, cmp.Diff(want, g.Cancellation()))
	}

	b.cancel(repo, id, func(g *goodsreceipt.GoodsReceipt) error {
		err := g.RequestCancel("wrong supplier", b.actor, attempt, at)
		want = g.Cancellation()
		return err
	})
	assertStored(goodsreceipt.StatusCancelling)

	b.cancel(repo, id, func(g *goodsreceipt.GoodsReceipt) error {
		_, err := g.FailCancel(attempt, "insufficient_stock", ids.NewV7().String(), "B1", 4, at)
		want = g.Cancellation()
		return err
	})
	assertStored(goodsreceipt.StatusReceived)
}

// A cancelled receipt frees its delivery keys, so the same delivery can be booked again.
func TestGoodsReceiptRepository_CancelledReleasesKeys(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	repo := adapters.NewGoodsReceiptRepository(purchasePool(t), b.tx)
	g := b.received(repo, 1, "DC-9")
	booked := func() bool {
		t.Helper()
		_, found, err := repo.GetBooking(t.Context(), b.tid, b.supplier.String(), goodsreceipt.RefKey(g.SupplierRef()), g.LineKeys())
		require.NoError(t, err)
		return found
	}
	require.True(t, booked())

	attempt, now := ids.NewV7().String(), time.Now().UTC()
	b.cancel(repo, g.ID(), func(g *goodsreceipt.GoodsReceipt) error {
		return g.RequestCancel("entered twice", b.actor, attempt, now)
	})
	require.True(t, booked(), "a cancelling receipt still holds its delivery")
	b.cancel(repo, g.ID(), func(g *goodsreceipt.GoodsReceipt) error {
		_, err := g.MaterialsWithdrawn(attempt, now)
		return err
	})
	require.False(t, booked())

	again, err := goodsreceipt.New(goodsreceipt.NewInput{ID: goodsreceipt.ID(ids.NewV7().String()), TenantID: b.tid, NumberSeq: 2,
		Actor: b.actor, SupplierID: b.supplier.String(), SupplierRef: "DC-9", ReceivedOn: g.ReceivedOn(), Now: now,
		Lines: []goodsreceipt.LineInput{{Kind: goodsreceipt.LineMaterial, ItemID: g.Lines()[0].ItemID, RatePaise: 100, ReceivedQty: 100}}})
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), again))
}

// GetByIDs reads several receipts in one round trip; an id with no receipt is left out.
func TestGoodsReceiptRepository_GetByIDs(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	repo := adapters.NewGoodsReceiptRepository(purchasePool(t), b.tx)
	first, second := b.received(repo, 1, "DC-1").ID(), b.received(repo, 2, "DC-2").ID()

	got, err := repo.GetByIDs(t.Context(), b.tid, []goodsreceipt.ID{first, second, goodsreceipt.ID(ids.NewV7().String())})
	require.NoError(t, err)

	found := make([]goodsreceipt.ID, 0, len(got))
	for _, g := range got {
		found = append(found, g.ID())
	}
	require.ElementsMatch(t, []goodsreceipt.ID{first, second}, found)
}

// Two teams booking one challan at once both pass the handler's look-up: the delivery key in the database
// refuses the second, naming the receipt that holds it.
func TestGoodsReceiptRepository_TheSameDeliveryIsBookedOnce(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	repo := adapters.NewGoodsReceiptRepository(purchasePool(t), b.tx)
	first := b.received(repo, 1, "DC-7")
	again, err := goodsreceipt.New(goodsreceipt.NewInput{ID: goodsreceipt.ID(ids.NewV7().String()), TenantID: b.tid, NumberSeq: 2,
		Actor: b.actor, SupplierID: b.supplier.String(), SupplierRef: "DC-7", ReceivedOn: first.ReceivedOn(), Now: time.Now().UTC(),
		Lines: []goodsreceipt.LineInput{{Kind: goodsreceipt.LineMaterial, ItemID: first.Lines()[0].ItemID, RatePaise: 100, ReceivedQty: 100}}})
	require.NoError(t, err)

	var dup *goodsreceipt.DuplicateError
	err = repo.Add(t.Context(), again)
	require.ErrorIs(t, err, goodsreceipt.ErrDuplicate)
	require.ErrorAs(t, err, &dup)
	require.Equal(t, int64(1), dup.NumberSeq)
}
