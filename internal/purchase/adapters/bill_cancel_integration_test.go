//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer, and
// RequireQueued bounds its own wait.
//
// arch-test:sql-contract — the supplier's money lock (cancel a bill against an application of credit to it).

package adapters_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
)

// A cancel racing an application of credit to the same bill queues on the supplier's money lock, then sees the
// settlement and is refused: a cancelled bill never holds money.
func TestCancelBill_QueuesBehindApplyCreditOnTheMoneyLock(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx := t.Context()
	p, x := b.paidAdvance(5_000), b.billOwing(1, 8_000)
	cancel := command.NewCancelBillHandler(b.tx, adapters.NewSupplierMoneyLock(purchasePool(t)),
		adapters.NewBillRepository(purchasePool(t), b.tx), adapters.NewDebitNoteRepository(purchasePool(t), b.tx), time.Now)

	pid, release, applied := b.holdApply(p, x, 4_000)
	proceeded, done := make(chan struct{}), make(chan error, 1)
	go func() {
		_, err := cancel.Handle(ctx, command.CancelBillCommand{TenantID: b.tid, Bill: x, Reason: "wrong invoice", Actor: b.actor})
		close(proceeded)
		done <- err
	}()
	queued := pgtest.RequireQueued(ctx, sharedPG.OwnerDSN(t), queuedOnMoneyLock, pid, proceeded)
	close(release)
	errApply, errCancel := <-applied, <-done

	require.NoError(t, queued, "the cancel must queue on the supplier's money lock")
	require.NoError(t, errApply)
	require.ErrorIs(t, errCancel, bill.ErrHasSettlements)
	require.Equal(t, int64(4_000), b.owed(x))
}

// A cancelled bill leaves payables, its receipt takes the billing back, and its invoice number is free again.
func TestCancelBill_ReleasesTheReceiptAndLeavesPayables(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx, pool := t.Context(), purchasePool(t)
	bills, receipts := adapters.NewBillRepository(pool, b.tx), adapters.NewGoodsReceiptRepository(pool, b.tx)
	g := b.receipt(b.supplier, 1, "DC-1", listDay(1), false)
	billed := func() int64 {
		got, err := receipts.GetByID(ctx, b.tid, g.ID())
		require.NoError(t, err)
		return got.Lines()[0].BilledQty
	}
	apply := func() {
		require.NoError(t, receipts.UpdateByID(ctx, b.tid, g.ID(), func(g *goodsreceipt.GoodsReceipt) (bool, error) {
			return true, g.ApplyBilling([]goodsreceipt.BillQty{{LineNo: 1, Qty: 1}}, creditNow())
		}))
	}
	apply()
	x := b.supplierBill(b.supplier, 1, "INV-1", listDay(2), g.ID().String())

	_, err := command.NewCancelBillHandler(b.tx, adapters.NewSupplierMoneyLock(pool), bills, adapters.NewDebitNoteRepository(pool, b.tx), creditNow).
		Handle(ctx, command.CancelBillCommand{TenantID: b.tid, Bill: x.ID(), Reason: "wrong invoice", Actor: b.actor})
	require.NoError(t, err)
	got, err := bills.GetByID(ctx, b.tid, x.ID())
	require.NoError(t, err)
	require.Equal(t, bill.StatusCancelled, got.Status())
	require.Equal(t, "wrong invoice", got.Cancellation().Reason)
	require.Zero(t, got.Outstanding())
	payables, err := adapters.BillReader{Reader: adapters.NewReader(pool, b.tx)}.
		Payables(ctx, b.tid, query.PayablesFilter{Today: creditDay}, query.Page{PageSize: 10})
	require.NoError(t, err)
	require.Empty(t, payables.Items)

	require.Len(t, got.ReceiptReleases(), 1)
	require.NoError(t, command.NewReleaseReceiptBillingHandler(receipts, creditNow).Handle(ctx, command.ReleaseReceiptBillingCommand{
		TenantID: b.tid, Receipt: g.ID().String(), BillID: x.ID().String(), Lines: []goodsreceipt.BillQty{{LineNo: 1, Qty: 1}}}))
	require.Zero(t, billed())
	released, err := receipts.GetByID(ctx, b.tid, g.ID())
	require.NoError(t, err)
	require.True(t, released.HasReleased(x.ID().String()), "the release is remembered, so its redelivery writes nothing")

	apply()
	b.supplierBill(b.supplier, 2, "INV-1", listDay(2), g.ID().String())
}

// Bills are read in the order they were entered: a back-dated bill never takes over an earlier bill-less note.
func TestBillRepository_ListLiveByReceipts_InEntryOrder(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	g := b.receipt(b.supplier, 1, "DC-1", listDay(1), false)
	first := b.supplierBill(b.supplier, 1, "INV-A", listDay(10), g.ID().String())
	second := b.supplierBill(b.supplier, 2, "INV-B", listDay(1), g.ID().String())

	got, err := adapters.NewBillRepository(purchasePool(t), b.tx).ListLiveByReceipts(t.Context(), b.tid, b.supplier.String(), []string{g.ID().String()})

	require.NoError(t, err)
	require.Len(t, got, 2)
	require.Equal(t, []bill.ID{first.ID(), second.ID()}, []bill.ID{got[0].ID(), got[1].ID()})
}
