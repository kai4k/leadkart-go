package command_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
)

type recordingReceipts struct {
	goodsreceipt.Repository
	log *lockLog
}

func (r recordingReceipts) UpdateByID(ctx context.Context, tid tenancy.ID, id goodsreceipt.ID, fn func(*goodsreceipt.GoodsReceipt) (bool, error)) error {
	r.log.locks = append(r.log.locks, "receipt "+id.String())
	return r.Repository.UpdateByID(ctx, tid, id, fn)
}

func TestCancelBill_HoldsNoReceiptRow(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := newID()
	id := w.openBillOf(sup, 9000, bill.ReviewOK, "")
	log := &lockLog{}
	h := command.NewCancelBillHandler(w.uow, recordingMoneyLock{log}, recordingBills{w.bills, log}, w.notes, clock)

	_, err := h.Handle(t.Context(), command.CancelBillCommand{TenantID: w.tenantID, Bill: id, Reason: "entered twice", Actor: w.actor})
	require.NoError(t, err)
	require.Equal(t, []string{"money " + sup, "bill " + id.String()}, log.locks)
	got, err := w.bills.GetByID(t.Context(), w.tenantID, id)
	require.NoError(t, err)
	require.Equal(t, bill.StatusCancelled, got.Status())

	_, err = h.Handle(t.Context(), command.CancelBillCommand{TenantID: w.tenantID, Bill: id, Reason: "again", Actor: w.actor})
	require.ErrorIs(t, err, bill.ErrAlreadyCancelled)
}

func TestReleaseReceiptBilling_ReplayLowersOnce(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	billID := newID()
	receipt := goodsreceipt.ID(newID())
	w.receipts.Receipts[receipt] = goodsreceipt.UnmarshalFromDB(goodsreceipt.Snapshot{ID: receipt, TenantID: w.tenantID, NumberSeq: 1,
		SupplierID: newID(), Status: goodsreceipt.StatusReceived, Billing: goodsreceipt.FullyBilled,
		Lines: []goodsreceipt.Line{{LineNo: 1, ReceivedQty: 100, BilledQty: 100}}})
	log := &lockLog{}
	h := command.NewReleaseReceiptBillingHandler(recordingReceipts{w.receipts, log}, clock)
	cmd := command.ReleaseReceiptBillingCommand{TenantID: w.tenantID, Receipt: receipt.String(), BillID: billID,
		Lines: []goodsreceipt.BillQty{{LineNo: 1, Qty: 40}}}

	for range 2 {
		require.NoError(t, h.Handle(t.Context(), cmd))
	}
	got, err := w.receipts.GetByID(t.Context(), w.tenantID, receipt)
	require.NoError(t, err)
	require.EqualValues(t, 60, got.Lines()[0].BilledQty)
	require.Equal(t, goodsreceipt.PartBilled, got.Billing())
	require.Equal(t, []string{"receipt " + receipt.String(), "receipt " + receipt.String()}, log.locks)
}

func TestApplyCredit_CancelledBillIsTargetNotOpen(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := newID()
	source := w.advance(sup, 9000)
	id := w.openBillOf(sup, 9000, bill.ReviewOK, "")
	require.NoError(t, w.bills.Bills[id].Cancel("entered twice", w.actor, fixedNow))

	err := w.applyHandler().Handle(t.Context(), w.applyCmd(sup, creditapplication.SourcePayment, source.String(),
		creditapplication.Line{TargetKind: creditapplication.TargetBill, TargetID: id.String(), AmountPaise: 100}))
	require.ErrorIs(t, err, creditapplication.ErrTargetNotOpen)
}
