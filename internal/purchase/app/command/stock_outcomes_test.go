package command_test

import (
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/purchaseorder"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
	"github.com/stretchr/testify/require"
	"testing"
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

func TestAbandonStockRequest_LeavesTheDocumentWaitingForInventory(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	rid, _ := w.pendingReceipt()
	n := newWorld(t)
	nid, _ := n.returnedNote()
	h := command.NewAbandonStockRequestHandler(w.receipts, n.notes, clock)

	require.NoError(t, h.Handle(t.Context(), command.AbandonStockRequestCommand{TenantID: w.tenantID, Receipt: rid, Actor: w.actor}))
	require.NoError(t, h.Handle(t.Context(), command.AbandonStockRequestCommand{TenantID: n.tenantID, Note: nid, Actor: w.actor}))
	require.Equal(t, goodsreceipt.StatusPending, w.receipts.Receipts[rid].Status(), "Inventory's answer decides it")
	require.Equal(t, debitnote.StatusPending, n.notes.Notes[nid].Status())
	require.Error(t, h.Handle(t.Context(), command.AbandonStockRequestCommand{TenantID: w.tenantID, Actor: w.actor}), "name a document")

	w.confirm(rid)
	require.ErrorIs(t, h.Handle(t.Context(), command.AbandonStockRequestCommand{TenantID: w.tenantID, Receipt: rid, Actor: w.actor}), goodsreceipt.ErrNotPending)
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

// computed40 is the value with GST of the 40 units at 5000 of billed: the invoice total before round-off.
const computed40 = 210000

// billedRoundedBy bills 40 units whose invoice total is off the computed one by roundOff.
func (w *world) billedRoundedBy(roundOff int64) (supplier.ID, bill.ID) {
	w.t.Helper()
	sup, grn := w.received()
	cmd := w.billCmd(sup, grn, 40, 0)
	cmd.InvoiceTotalPaise += roundOff
	out, err := w.billHandler("29").Handle(w.t.Context(), cmd)
	require.NoError(w.t, err)
	require.Equal(w.t, roundOff, w.bills.Bills[out.BillID].RoundOff())
	return sup, out.BillID
}

func (w *world) shortOf(sup supplier.ID, b bill.ID, lineNo int, qty int64) (debitnote.ID, error) {
	return w.issueNote(sup, b, debitnote.ReasonShort, command.DebitNoteLine{BillLineNo: lineNo, Qty: qty})
}

// The note that debits the last units of the bill carries the invoice round-off, so a fully returned bill
// owes nothing, whichever way the supplier rounded.
func TestDebitNoteRoundOff_AFullyReturnedBillOwesNothing(t *testing.T) {
	t.Parallel()
	for name, roundOff := range map[string]int64{"rounded down": -37, "rounded up": 37, "exact": 0} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			sup, b := w.billedRoundedBy(roundOff)
			first, err := w.shortOf(sup, b, 1, 15)
			require.NoError(t, err)
			require.Zero(t, w.notes.Notes[first].RoundOff(), "units are left")
			last, err := w.shortOf(sup, b, 1, 25)
			require.NoError(t, err)
			require.Equal(t, roundOff, w.notes.Notes[last].RoundOff())
			require.Equal(t, computed40+roundOff, w.notes.Notes[first].Amount()+w.notes.Notes[last].Amount())
			require.Zero(t, w.bills.Bills[b].Outstanding())
		})
	}
}

// A goods return carries it too, and a failed note restores exactly what it took; the next return of the
// units carries it again.
func TestDebitNoteRoundOff_AFailedNoteRestoresIt(t *testing.T) {
	t.Parallel()
	for name, roundOff := range map[string]int64{"rounded down": -37, "rounded up": 37} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			sup, b := w.billedRoundedBy(roundOff)
			batch := w.batchOf(b)
			w.quarantine.held[batch] = 40
			back := command.DebitNoteLine{BatchID: batch, Qty: 40}
			id, err := w.issueNote(sup, b, debitnote.ReasonExpired, back)
			require.NoError(t, err)
			require.Zero(t, w.bills.Bills[b].Outstanding())

			require.NoError(t, command.NewFailDebitNoteHandler(w.uow, w.money, w.notes, w.bills, clock).Handle(t.Context(),
				command.FailDebitNoteCommand{TenantID: w.tenantID, NoteID: id, Failure: debitnote.Failure{Code: debitnote.FailureNotQuarantined, BatchID: batch}}))
			require.Equal(t, computed40+roundOff, w.bills.Bills[b].Outstanding())
			require.Zero(t, w.bills.Bills[b].Debited())

			again, err := w.issueNote(sup, b, debitnote.ReasonExpired, back)
			require.NoError(t, err)
			require.Equal(t, roundOff, w.notes.Notes[again].RoundOff())
			require.Zero(t, w.bills.Bills[b].Outstanding())
		})
	}
}

// When an earlier note fails after a later one carried the round-off, the carrier keeps it and the units
// returned again do not carry it twice.
func TestDebitNoteRoundOff_IsCarriedOnce(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, b := w.billedRoundedBy(-37)
	batch := w.batchOf(b)
	w.quarantine.held[batch] = 40
	first, err := w.issueNote(sup, b, debitnote.ReasonExpired, command.DebitNoteLine{BatchID: batch, Qty: 15})
	require.NoError(t, err)
	_, err = w.shortOf(sup, b, 1, 25)
	require.NoError(t, err)
	require.NoError(t, command.NewFailDebitNoteHandler(w.uow, w.money, w.notes, w.bills, clock).Handle(t.Context(),
		command.FailDebitNoteCommand{TenantID: w.tenantID, NoteID: first, Failure: debitnote.Failure{Code: debitnote.FailureNotQuarantined, BatchID: batch}}))
	again, err := w.shortOf(sup, b, 1, 15)
	require.NoError(t, err)
	require.Zero(t, w.notes.Notes[again].RoundOff())
	require.Zero(t, w.bills.Bills[b].Outstanding())
}

// On a bill of several lines the note that empties the last one carries it, whichever line that is.
func TestDebitNoteRoundOff_LastNoteOnAnyLine(t *testing.T) {
	t.Parallel()
	for name, order := range map[string][]int{"line 2 last": {1, 2}, "line 1 last": {2, 1}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			sup := w.manufacturer(gstinKA)
			po := w.placedOrder(sup, w.carton(0))
			receive := func(ref string) string {
				out, err := w.grnHandler().Handle(t.Context(), command.PostGoodsReceiptCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(),
					PurchaseOrderID: po.String(), SupplierRef: ref, ReceivedOn: fixedNow, Lines: []command.ReceiptLine{w.medicineLine(1, 30, 0, 0)}})
				require.NoError(t, err)
				w.confirm(out.ReceiptID)
				return out.ReceiptID.String()
			}
			one, two := receive("CH-1"), receive("CH-2")
			const total = 2 * 157500 // 30 units at 5000 with 5%, twice
			out, err := w.billHandler("29").Handle(t.Context(), command.PostBillCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(),
				InvoiceNo: "INV/0043", BillDate: fixedNow, ITCEligible: true, InvoiceTotalPaise: total - 41,
				Lines: []command.BillLine{{GRNID: one, GRNLineNo: 1, Qty: 30}, {GRNID: two, GRNLineNo: 1, Qty: 30}}})
			require.NoError(t, err)

			first, err := w.shortOf(sup, out.BillID, order[0], 30)
			require.NoError(t, err)
			require.Zero(t, w.notes.Notes[first].RoundOff())
			last, err := w.shortOf(sup, out.BillID, order[1], 30)
			require.NoError(t, err)
			require.EqualValues(t, -41, w.notes.Notes[last].RoundOff())
			require.Zero(t, w.bills.Bills[out.BillID].Outstanding())
		})
	}
}

// Money already paid: a partial return carries no round-off; what no longer fits the bill becomes credit;
// a rounded-up total is taken only as far as is still owed.
func TestDebitNoteRoundOff_PartlyPaid(t *testing.T) {
	t.Parallel()
	paid := func(t *testing.T, roundOff, amount int64) (*world, supplier.ID, bill.ID) {
		t.Helper()
		w := newWorld(t)
		sup, b := w.billedRoundedBy(roundOff)
		_, err := w.payHandler(0).Handle(t.Context(), w.pay(sup, amount, payment.MethodNEFT, toBill(b.String(), amount)))
		require.NoError(t, err)
		return w, sup, b
	}
	t.Run("half paid", func(t *testing.T) {
		t.Parallel()
		w, sup, b := paid(t, -37, 100000)
		id, err := w.shortOf(sup, b, 1, 10)
		require.NoError(t, err)
		require.Zero(t, w.notes.Notes[id].RoundOff())
		owed := w.bills.Bills[b].Outstanding()
		require.Equal(t, computed40-37-100000-w.notes.Notes[id].Amount(), owed)
		rest, err := w.shortOf(sup, b, 1, 30)
		require.NoError(t, err)
		require.Equal(t, w.notes.Notes[rest].Amount()-owed, w.notes.Notes[rest].OverBillPaise())
		require.Zero(t, w.bills.Bills[b].Outstanding())
	})
	t.Run("part of the round up is paid", func(t *testing.T) {
		t.Parallel()
		w, sup, b := paid(t, 37, 20)
		id, err := w.shortOf(sup, b, 1, 40)
		require.NoError(t, err)
		require.EqualValues(t, 37, w.notes.Notes[id].RoundOff())
		require.EqualValues(t, 20, w.notes.Notes[id].OverBillPaise())
		require.Zero(t, w.bills.Bills[b].Outstanding())
	})
	t.Run("the round up is paid", func(t *testing.T) {
		t.Parallel()
		w, sup, b := paid(t, 37, 37)
		id, err := w.shortOf(sup, b, 1, 40)
		require.NoError(t, err)
		require.EqualValues(t, 37, w.notes.Notes[id].RoundOff())
		require.EqualValues(t, 37, w.notes.Notes[id].OverBillPaise())
		require.Zero(t, w.bills.Bills[b].Outstanding())
	})
}
