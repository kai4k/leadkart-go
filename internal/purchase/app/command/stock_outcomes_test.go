package command_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/purchaseorder"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// pendingReceipt posts a receipt of 60 medicines against a fresh order and leaves it Pending.
func (w *world) pendingReceipt() (goodsreceipt.ID, string) {
	w.t.Helper()
	sup := w.manufacturer("27AAAPL1234C1Z5")
	po := w.placedOrder(sup, w.carton(0))
	out, err := w.grnHandler().Handle(w.t.Context(), command.PostGoodsReceiptCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(),
		PurchaseOrderID: po.String(), SupplierRef: "CH-7", ReceivedOn: fixedNow, Lines: []command.ReceiptLine{w.medicineLine(1, 60, 0, 0)}})
	require.NoError(w.t, err)
	return out.ReceiptID, po.String()
}

func TestPostGoodsReceipt_JudgeRefusalWritesNothing(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := w.manufacturer(gstinKA)
	po := w.placedOrder(sup, w.carton(0))
	post := command.PostGoodsReceiptCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(),
		PurchaseOrderID: po.String(), SupplierRef: "CH-8", ReceivedOn: fixedNow, Lines: []command.ReceiptLine{w.medicineLine(1, 60, 0, 0)}}

	w.judge.refuse = map[int]command.LineVerdict{1: {Code: string(goodsreceipt.FailureBatchExpired)}}
	_, err := w.grnHandler().Handle(t.Context(), post)
	require.ErrorIs(t, err, command.ErrBatchExpired)
	require.Empty(t, w.receipts.Receipts)
	l1, _ := w.orders.Orders[po].Line(1)
	require.Zero(t, l1.ReceivedQty, "a refused line never reaches the order")
}

func TestPostGoodsReceipt_AllRejectedLineIsNotAskedAndIsReceivedAtOnce(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := w.manufacturer(gstinKA)
	out, err := w.grnHandler().Handle(t.Context(), command.PostGoodsReceiptCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(),
		SupplierRef: "CH-9", ReceivedOn: fixedNow, Lines: []command.ReceiptLine{w.medicineLine(0, 0, 0, 12)}})
	require.NoError(t, err)
	require.Empty(t, w.judge.asked, "a line taking no units has no batch to judge, so no zero-unit batch is ever asked for")
	require.Equal(t, goodsreceipt.StatusReceived, out.Status)
}

func TestFailReceipt_ReversesTheOrder(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	id, po := w.pendingReceipt()
	l1, _ := w.orders.Orders[purchaseorder.ID(po)].Line(1)
	require.EqualValues(t, 60, l1.ReceivedQty)

	h := command.NewFailReceiptHandler(w.uow, w.receipts, w.orders, clock)
	f := goodsreceipt.Failure{Code: goodsreceipt.FailureBatchExpired, LineNo: 1}
	require.NoError(t, h.Handle(t.Context(), command.FailReceiptCommand{TenantID: w.tenantID, ReceiptID: id, Failure: f}))
	g := w.receipts.Receipts[id]
	require.Equal(t, goodsreceipt.StatusFailed, g.Status())
	require.Equal(t, f, g.Failure())
	l1, _ = w.orders.Orders[purchaseorder.ID(po)].Line(1)
	require.Zero(t, l1.ReceivedQty, "the over-receipt lock is released")

	// a repeated answer changes nothing, and a late yes does not undo the no
	require.NoError(t, h.Handle(t.Context(), command.FailReceiptCommand{TenantID: w.tenantID, ReceiptID: id, Failure: f}))
	w.confirm(id)
	require.Equal(t, goodsreceipt.StatusFailed, w.receipts.Receipts[id].Status())
}

func TestConfirmReceipt_AttachesBatchesAndMovesMaterials(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := w.manufacturer(gstinKA)
	carton := w.carton(0)
	po := w.placedOrder(sup, carton)
	out, err := w.grnHandler().Handle(t.Context(), command.PostGoodsReceiptCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(),
		PurchaseOrderID: po.String(), SupplierRef: "CH-10", ReceivedOn: fixedNow, Lines: []command.ReceiptLine{
			w.medicineLine(1, 60, 0, 0),
			{Kind: goodsreceipt.LineMaterial, ItemID: carton.String(), POLineNo: 2, ReceivedQty: 500},
		}})
	require.NoError(t, err)
	require.Zero(t, w.materials.Materials[carton].OnHand(), "packing material waits for the whole receipt")

	w.confirm(out.ReceiptID)
	g := w.receipts.Receipts[out.ReceiptID]
	require.Equal(t, goodsreceipt.StatusReceived, g.Status())
	require.NotEmpty(t, g.Lines()[0].BatchID)
	require.EqualValues(t, 500, w.materials.Materials[carton].OnHand())

	w.confirm(out.ReceiptID)
	require.EqualValues(t, 500, w.materials.Materials[carton].OnHand(), "a redelivered yes moves the material once")
}

func TestPostBill_APendingReceiptIsNotBillable(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	id, _ := w.pendingReceipt()
	sup := w.receipts.Receipts[id].SupplierID()
	_, err := w.billHandler("29").Handle(t.Context(), w.billCmd(supplier.ID(sup), id, 10, 0))
	require.ErrorIs(t, err, command.ErrReceiptNotReceived)
}

// returnedNote issues a goods-return note against a billed receipt and leaves it Pending.
func (w *world) returnedNote() (debitnote.ID, bill.ID) {
	w.t.Helper()
	sup, b := w.billed()
	batch := w.batchOf(b)
	w.quarantine.held[batch] = 10
	out, err := w.noteHandler().Handle(w.t.Context(), command.IssueDebitNoteCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(), BillID: b.String(),
		Reason: debitnote.ReasonDamaged, Lines: []command.DebitNoteLine{{BatchID: batch, Qty: 10}}})
	require.NoError(w.t, err)
	require.Equal(w.t, debitnote.StatusPending, out.Status)
	return out.NoteID, b
}

func TestIssueDebitNote_PendingLowersTheBill(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	id, b := w.returnedNote()
	require.EqualValues(t, 210000-52500, w.bills.Bills[b].Outstanding())

	h := command.NewIssueDebitNoteOnReturnHandler(w.uow, w.money, w.notes, clock)
	require.NoError(t, h.Handle(t.Context(), command.IssueDebitNoteOnReturnCommand{TenantID: w.tenantID, NoteID: id}))
	require.Equal(t, debitnote.StatusIssued, w.notes.Notes[id].Status())
	require.NoError(t, h.Handle(t.Context(), command.IssueDebitNoteOnReturnCommand{TenantID: w.tenantID, NoteID: id}), "a repeat is a no-op")
	require.EqualValues(t, 210000-52500, w.bills.Bills[b].Outstanding())
}

func TestFailDebitNote_RestoresTheBill(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	id, b := w.returnedNote()
	h := command.NewFailDebitNoteHandler(w.uow, w.money, w.notes, w.bills, clock)
	f := debitnote.Failure{Code: debitnote.FailureNotQuarantined, BatchID: w.batchOf(b)}
	require.NoError(t, h.Handle(t.Context(), command.FailDebitNoteCommand{TenantID: w.tenantID, NoteID: id, Failure: f}))
	require.Equal(t, debitnote.StatusFailed, w.notes.Notes[id].Status())
	require.Equal(t, f, w.notes.Notes[id].Failure())
	require.EqualValues(t, 210000, w.bills.Bills[b].Outstanding())
	require.Zero(t, w.bills.Bills[b].Debited())

	require.NoError(t, h.Handle(t.Context(), command.FailDebitNoteCommand{TenantID: w.tenantID, NoteID: id, Failure: f}))
	require.EqualValues(t, 210000, w.bills.Bills[b].Outstanding(), "a repeated no restores the bill once")
	require.NoError(t, command.NewIssueDebitNoteOnReturnHandler(w.uow, w.money, w.notes, clock).Handle(t.Context(), command.IssueDebitNoteOnReturnCommand{TenantID: w.tenantID, NoteID: id}))
	require.Equal(t, debitnote.StatusFailed, w.notes.Notes[id].Status(), "a late yes does not undo the no")
}

func TestResendStockRequest_OnlyWhilePending(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	rid, _ := w.pendingReceipt()
	n := newWorld(t) // its own supplier and material names
	nid, _ := n.returnedNote()
	h := command.NewResendStockRequestHandler(w.receipts, n.notes, clock)

	require.NoError(t, h.Handle(t.Context(), command.ResendStockRequestCommand{TenantID: w.tenantID, Receipt: rid}))
	require.NoError(t, h.Handle(t.Context(), command.ResendStockRequestCommand{TenantID: n.tenantID, Note: nid}))
	require.Error(t, h.Handle(t.Context(), command.ResendStockRequestCommand{TenantID: w.tenantID}), "name a document")

	w.confirm(rid)
	require.ErrorIs(t, h.Handle(t.Context(), command.ResendStockRequestCommand{TenantID: w.tenantID, Receipt: rid}), goodsreceipt.ErrNotPending)
	require.NoError(t, command.NewIssueDebitNoteOnReturnHandler(n.uow, n.money, n.notes, clock).Handle(t.Context(), command.IssueDebitNoteOnReturnCommand{TenantID: n.tenantID, NoteID: nid}))
	require.ErrorIs(t, h.Handle(t.Context(), command.ResendStockRequestCommand{TenantID: n.tenantID, Note: nid}), debitnote.ErrNotPending)
}

// A failed receipt releases the delivery it booked: the person fixes the cause and posts the same delivery again
// (design §10, call 3), instead of being told it is a duplicate of the failed receipt.
func TestFailReceipt_ReleasesTheBookingSoTheSameDeliveryCanBePostedAgain(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := w.manufacturer(gstinKA)
	po := w.placedOrder(sup, w.carton(0))
	post := command.PostGoodsReceiptCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(),
		PurchaseOrderID: po.String(), SupplierRef: "CH-11", ReceivedOn: fixedNow, Lines: []command.ReceiptLine{w.medicineLine(1, 60, 0, 0)}}
	first, err := w.grnHandler().Handle(t.Context(), post)
	require.NoError(t, err)

	_, err = w.grnHandler().Handle(t.Context(), post)
	require.Error(t, err, "while the first is pending the delivery is booked")

	require.NoError(t, command.NewFailReceiptHandler(w.uow, w.receipts, w.orders, clock).Handle(t.Context(),
		command.FailReceiptCommand{TenantID: w.tenantID, ReceiptID: first.ReceiptID, Failure: goodsreceipt.Failure{Code: goodsreceipt.FailureProductInactive, LineNo: 1}}))
	again, err := w.grnHandler().Handle(t.Context(), post)
	require.NoError(t, err, "the failed receipt no longer books the delivery")
	require.NotEqual(t, first.ReceiptID, again.ReceiptID)
	require.Equal(t, "GRN-0002", again.Number)
}
