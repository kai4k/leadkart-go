//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
)

// stallNow is the clock of the stall tests: years before any other test's rows, so a count across every
// company (the gauge runs as the platform) sees no other test's rows; an earlier run's stay, so the test counts its own.
var stallNow = time.Date(2001, 3, 1, 12, 0, 0, 0, time.UTC)

// A receipt or a return note pending for 6 minutes is stalled; 4 minutes is not yet; a settled one never is,
// however old. Counted across every company.
func TestSagaStallPG_CountsOnlyPendingPastTheCutoff(t *testing.T) {
	b := newOpeningBooks(t)
	pool := purchasePool(t)
	receipts, notes := adapters.NewGoodsReceiptRepository(pool, b.tx), adapters.NewDebitNoteRepository(pool, b.tx)
	seq := int64(0)
	receipt := func(at time.Time, product bool) {
		t.Helper()
		seq++
		line := goodsreceipt.LineInput{Kind: goodsreceipt.LineMaterial, ItemID: ids.NewV7().String(), RatePaise: 100, ReceivedQty: 10}
		if product { // a product line asks Inventory: the receipt stays pending until it answers
			line = goodsreceipt.LineInput{Kind: goodsreceipt.LineProduct, ItemID: ids.NewV7().String(), RatePaise: 100, ReceivedQty: 10,
				MRPPaise: 200, BatchNumber: "B-1", MfgDate: time.Date(2000, 6, 1, 0, 0, 0, 0, time.UTC),
				ExpiryDate: time.Date(2002, 5, 31, 0, 0, 0, 0, time.UTC), ManufacturerName: "Maker"}
		}
		g, err := goodsreceipt.New(goodsreceipt.NewInput{ID: goodsreceipt.ID(ids.NewV7().String()), TenantID: b.tid, NumberSeq: seq,
			Actor: b.actor, SupplierID: b.supplier.String(), SupplierRef: "DC-" + ids.NewV7().String()[:8], ReceivedOn: at, Now: at,
			Lines: []goodsreceipt.LineInput{line}})
		require.NoError(t, err)
		require.Equal(t, product, g.Status() == goodsreceipt.StatusPending)
		require.NoError(t, receipts.Add(t.Context(), g))
	}
	note := func(at time.Time, reason debitnote.Reason) {
		t.Helper()
		seq++
		line := debitnote.LineInput{Description: "short supply", Qty: 1, RatePaise: 4_000}
		if reason.ReturnsGoods() { // a return asks Inventory to send the units back: pending until it answers
			line = debitnote.LineInput{Description: "expired stock", Qty: 1, RatePaise: 4_000, ProductID: ids.NewV7().String(), BatchID: ids.NewV7().String()}
		}
		d, err := debitnote.New(debitnote.NewInput{ID: debitnote.ID(ids.NewV7().String()), TenantID: b.tid, NumberSeq: seq, Actor: b.actor,
			SupplierID: b.supplier.String(), Reason: reason, Now: at, Lines: []debitnote.LineInput{line}})
		require.NoError(t, err)
		require.NoError(t, b.underMoneyLock(b.supplier, func(ctx context.Context) error { return notes.Add(ctx, d) }))
	}

	stall := adapters.NewSagaStallPG(pool, b.tx)
	cutoff := stallNow.Add(-messaging.SagaStallAfter)
	counts := func() (receipts, notes int64) {
		t.Helper()
		receipts, err := stall.CountStalledGoodsReceipts(t.Context(), cutoff)
		require.NoError(t, err)
		notes, err = stall.CountStalledDebitNotes(t.Context(), cutoff)
		require.NoError(t, err)
		return receipts, notes
	}
	// the gauge counts across every company: what another run (or -count=2) left stays, so the test measures
	// what its own rows add
	receiptsBefore, notesBefore := counts()

	receipt(stallNow.Add(-6*time.Minute), true)
	receipt(stallNow.Add(-4*time.Minute), true)
	receipt(stallNow.Add(-time.Hour), false)
	note(stallNow.Add(-6*time.Minute), debitnote.ReasonExpired)
	note(stallNow.Add(-4*time.Minute), debitnote.ReasonDamaged)
	note(stallNow.Add(-time.Hour), debitnote.ReasonShort)

	receiptsAfter, notesAfter := counts()
	require.Equal(t, int64(1), receiptsAfter-receiptsBefore, "the receipt pending for 6 minutes only")
	require.Equal(t, int64(1), notesAfter-notesBefore, "the return pending for 6 minutes only")
}
