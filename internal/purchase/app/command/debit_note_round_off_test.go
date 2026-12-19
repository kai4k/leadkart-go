package command_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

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

// Money already paid: a partial return carries no round-off; a note that no longer fits is still refused;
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
		_, err = w.shortOf(sup, b, 1, 30)
		require.ErrorIs(t, err, bill.ErrExceedsOutstanding)
		require.Equal(t, computed40-37-100000-w.notes.Notes[id].Amount(), w.bills.Bills[b].Outstanding())
	})
	t.Run("part of the round up is paid", func(t *testing.T) {
		t.Parallel()
		w, sup, b := paid(t, 37, 20)
		id, err := w.shortOf(sup, b, 1, 40)
		require.NoError(t, err)
		require.EqualValues(t, 17, w.notes.Notes[id].RoundOff())
		require.Zero(t, w.bills.Bills[b].Outstanding())
	})
	t.Run("the round up is paid", func(t *testing.T) {
		t.Parallel()
		w, sup, b := paid(t, 37, 37)
		id, err := w.shortOf(sup, b, 1, 40)
		require.NoError(t, err)
		require.Zero(t, w.notes.Notes[id].RoundOff())
		require.Zero(t, w.bills.Bills[b].Outstanding())
	})
}
