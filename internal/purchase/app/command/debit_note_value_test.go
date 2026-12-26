package command_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// receivedOf books a confirmed receipt of received medicines plus free ones, at 5000 paise, against a fresh order.
func (w *world) receivedOf(received, free int64) (supplier.ID, goodsreceipt.ID, string) {
	w.t.Helper()
	sup := w.manufacturer(gstinKA)
	po := w.placedOrder(sup, w.carton(0))
	out, err := w.grnHandler().Handle(w.t.Context(), command.PostGoodsReceiptCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(),
		PurchaseOrderID: po.String(), SupplierRef: "CH-1", ReceivedOn: fixedNow, Lines: []command.ReceiptLine{w.medicineLine(1, received, free, 0)}})
	require.NoError(w.t, err)
	w.confirm(out.ReceiptID)
	batch := w.receipts.Receipts[out.ReceiptID].Lines()[0].BatchID
	w.quarantine.held[batch] = 1000
	return sup, out.ReceiptID, batch
}

func (w *world) returnOf(sup supplier.ID, billID, batch string, qty int64) (debitnote.ID, error) {
	out, err := w.noteHandler().Handle(w.t.Context(), command.IssueDebitNoteCommand{TenantID: w.tenantID, Actor: w.actor,
		SupplierID: sup.String(), BillID: billID, Reason: debitnote.ReasonDamaged, Lines: []command.DebitNoteLine{{BatchID: batch, Qty: qty}}})
	return out.NoteID, err
}

// P2: units no bill has billed go back as stock only.
func TestDebitNote_UnbilledReturnCarriesNoMoney(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, _, batch := w.receivedOf(10, 0)

	id, err := w.returnOf(sup, "", batch, 10)

	require.NoError(t, err)
	require.Zero(t, w.notes.Notes[id].Amount())
}

// P2: money is capped at the billed units, across notes.
func TestDebitNote_ReturnMoneyCappedAtBilledAcrossNotes(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, grn, batch := w.receivedOf(10, 0)
	_, err := w.billHandler("29").Handle(t.Context(), w.billCmd(sup, grn, 4, 0))
	require.NoError(t, err)

	first, err := w.returnOf(sup, "", batch, 3)
	require.NoError(t, err)
	second, err := w.returnOf(sup, "", batch, 3)
	require.NoError(t, err)

	require.EqualValues(t, 15000, w.notes.Notes[first].Taxable())
	require.EqualValues(t, 5000, w.notes.Notes[second].Taxable(), "one billed unit is left")
}

// P3: no more goes back than the receipt line brought in, billed or not.
func TestDebitNote_ReturnCappedAtReceivedAcrossNotes(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, grn, batch := w.receivedOf(10, 0)
	b, err := w.billHandler("29").Handle(t.Context(), w.billCmd(sup, grn, 10, 0))
	require.NoError(t, err)
	_, err = w.returnOf(sup, b.BillID.String(), batch, 6)
	require.NoError(t, err)

	_, err = w.returnOf(sup, "", batch, 5)

	require.ErrorIs(t, err, debitnote.ErrInvalid)
}

// P5: a goods return takes nothing off a bill that did not bill the goods.
func TestDebitNote_ReturnRefusesALineNotOnTheNamedBill(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, grn, _ := w.receivedOf(10, 0)
	po := w.receipts.Receipts[grn].PurchaseOrderID()
	b, err := w.billHandler("29").Handle(t.Context(), w.billCmd(sup, grn, 10, 0))
	require.NoError(t, err)
	other, err := w.grnHandler().Handle(t.Context(), command.PostGoodsReceiptCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(),
		PurchaseOrderID: po, SupplierRef: "CH-2", ReceivedOn: fixedNow, Lines: []command.ReceiptLine{w.medicineLine(1, 10, 0, 0)}})
	require.NoError(t, err)
	w.confirm(other.ReceiptID)
	batch := w.receipts.Receipts[other.ReceiptID].Lines()[0].BatchID
	w.quarantine.held[batch] = 10

	_, err = w.returnOf(sup, b.BillID.String(), batch, 1)

	require.ErrorIs(t, err, debitnote.ErrInvalid)
	require.Zero(t, w.bills.Bills[b.BillID].Debited())
}

// P4: a return on a paid bill is valued after the bill's discounts, and what the bill no longer owes is credit.
func TestDebitNote_ReturnOnAPaidBillIsValuedFromTheBill(t *testing.T) {
	t.Parallel()
	for name, named := range map[string]bool{"naming the bill": true, "naming no bill": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			sup, grn, batch := w.receivedOf(10, 0)
			cmd := w.billCmd(sup, grn, 10, 0) // 5000 at the receipt, 4000 after the scheme discount
			cmd.Lines[0].SchemeDiscountPaise, cmd.InvoiceTotalPaise = 10000, 42000
			out, err := w.billHandler("29").Handle(t.Context(), cmd)
			require.NoError(t, err)
			b := out.BillID
			_, err = w.payHandler(0).Handle(t.Context(), w.pay(sup, 42000, "neft", toBill(b.String(), 42000)))
			require.NoError(t, err)
			billID := ""
			if named {
				billID = b.String()
			}

			id, err := w.returnOf(sup, billID, batch, 10)
			require.NoError(t, err)
			n := w.notes.Notes[id]
			require.EqualValues(t, 40000, n.Taxable())
			require.NoError(t, n.Issue(fixedNow))
			require.EqualValues(t, 42000, n.UnappliedPaise())
		})
	}
}

// P15: free units go back, at no money.
func TestDebitNote_FreeUnitsAreReturnable(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, grn, batch := w.receivedOf(10, 2)
	b, err := w.billHandler("29").Handle(t.Context(), w.billCmd(sup, grn, 10, 0))
	require.NoError(t, err)
	_, err = w.returnOf(sup, b.BillID.String(), batch, 10)
	require.NoError(t, err)

	id, err := w.returnOf(sup, b.BillID.String(), batch, 2)

	require.NoError(t, err)
	require.Zero(t, w.notes.Notes[id].Amount())
}

// P6: a receipt a live debit note names is not cancelled.
func TestCancelGoodsReceipt_RefusesAReceiptWithADebitNote(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, grn, batch := w.receivedOf(10, 0)
	_, err := w.returnOf(sup, "", batch, 2)
	require.NoError(t, err)

	err = w.cancelReceipt(grn)

	require.Error(t, err)
	require.Equal(t, goodsreceipt.StatusReceived, w.receipts.Receipts[grn].Status())
}

// A note that names no bill is valued from the bill all the same, so that bill cannot be cancelled.
func TestCancelBill_RefusesABillABillLessReturnTookMoneyFrom(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, grn, batch := w.receivedOf(10, 0)
	b, err := w.billHandler("29").Handle(t.Context(), w.billCmd(sup, grn, 10, 0))
	require.NoError(t, err)
	_, err = w.returnOf(sup, "", batch, 2)
	require.NoError(t, err)
	h := command.NewCancelBillHandler(w.uow, w.money, w.bills, w.notes, clock)

	_, err = h.Handle(t.Context(), command.CancelBillCommand{TenantID: w.tenantID, Bill: b.BillID, Reason: "entered twice", Actor: w.actor})

	require.ErrorIs(t, err, bill.ErrHasSettlements)
}

// Units returned before any bill are not billed afterwards; free units absorb a return first.
func TestPostBill_RefusesUnitsAlreadyReturned(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ free, returned, billable int64 }{
		"no free units":             {free: 0, returned: 4, billable: 6},
		"within the free units":     {free: 2, returned: 2, billable: 10},
		"more than the free units":  {free: 2, returned: 5, billable: 7},
		"everything that came in":   {free: 0, returned: 10, billable: 0},
		"all paid units, free held": {free: 2, returned: 10, billable: 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			sup, grn, batch := w.receivedOf(10, tc.free)
			_, err := w.returnOf(sup, "", batch, tc.returned)
			require.NoError(t, err)

			_, err = w.billHandler("29").Handle(t.Context(), w.billCmd(sup, grn, tc.billable+1, 0))
			require.ErrorIs(t, err, goodsreceipt.ErrOverBilled)
			if tc.billable > 0 {
				_, err = w.billHandler("29").Handle(t.Context(), w.billCmd(sup, grn, tc.billable, 0))
				require.NoError(t, err)
			}
		})
	}
}

// Units drawn at no value, because a rate difference debited the line's whole value, do not block the free units.
func TestDebitNote_FreeUnitsReturnAfterAFullRateDifference(t *testing.T) {
	t.Parallel()
	for name, parts := range map[string][]int64{"in one note": {12}, "in two notes": {10, 2}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			sup, grn, batch := w.receivedOf(10, 2)
			b, err := w.billHandler("29").Handle(t.Context(), w.billCmd(sup, grn, 10, 0))
			require.NoError(t, err)
			_, err = w.issueNote(sup, b.BillID, debitnote.ReasonRateDifference, command.DebitNoteLine{BillLineNo: 1, Qty: 10, RatePaise: 5000})
			require.NoError(t, err)

			for _, qty := range parts {
				id, err := w.returnOf(sup, b.BillID.String(), batch, qty)
				require.NoError(t, err)
				require.Zero(t, w.notes.Notes[id].Amount())
			}
		})
	}
}
