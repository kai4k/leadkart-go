package command_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/material"
)

// receivedCartons puts a received receipt of 10 cartons in the repository; the material holds onHand of them.
func (w *world) receivedCartons(onHand, billed int64) (goodsreceipt.ID, material.ID) {
	w.t.Helper()
	mat, id := w.carton(onHand), goodsreceipt.ID(newID())
	require.NoError(w.t, w.receipts.Add(w.t.Context(), goodsreceipt.UnmarshalFromDB(goodsreceipt.Snapshot{
		ID: id, TenantID: w.tenantID, NumberSeq: 1, SupplierID: newID(), Status: goodsreceipt.StatusReceived,
		Lines: []goodsreceipt.Line{{LineNo: 1, Kind: goodsreceipt.LineMaterial, ItemID: string(mat), ReceivedQty: 10, BilledQty: billed}},
	})))
	return id, mat
}

func (w *world) cancelReceipt(id goodsreceipt.ID) error {
	h := command.NewCancelGoodsReceiptHandler(command.ReceiptCancelDeps{UoW: w.uow, Lock: fakeMaterialLock{},
		Receipts: w.receipts, Orders: w.orders, Materials: w.materials, Now: clock, NewID: newID}, w.money, w.notes)
	return h.Handle(w.t.Context(), command.CancelGoodsReceiptCommand{TenantID: w.tenantID, Receipt: id, Reason: "wrong supplier", Actor: w.actor})
}

func TestCancelGoodsReceipt_StartsTheSaga(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	id, _ := w.receivedCartons(10, 0)

	require.NoError(t, w.cancelReceipt(id))

	require.Equal(t, goodsreceipt.StatusCancelling, w.receipts.Receipts[id].Status())
}

func TestCancelGoodsReceipt_RefusesABilledReceipt(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	id, _ := w.receivedCartons(10, 4)

	require.ErrorIs(t, w.cancelReceipt(id), goodsreceipt.ErrBilled)
}

func TestCancelGoodsReceipt_RefusesUsedPackingMaterial(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	id, _ := w.receivedCartons(9, 0)

	var short *command.MaterialUsedError
	require.ErrorAs(t, w.cancelReceipt(id), &short)
	require.Zero(t, short.Line)
}
