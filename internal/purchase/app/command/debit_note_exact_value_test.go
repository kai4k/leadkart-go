package command_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// billedExact posts a bill of qty units whose line is worth exactly taxable (the unit rate rounded up,
// the excess off as a scheme discount), with the invoice total that goes with it.
func (w *world) billedExact(qty, taxable int64) (supplier.ID, bill.ID) {
	w.t.Helper()
	sup, grn := w.received()
	rate := (taxable + qty - 1) / qty
	cmd := w.billCmd(sup, grn, qty, rate)
	cmd.Lines[0].SchemeDiscountPaise = rate*qty - taxable
	cmd.InvoiceTotalPaise = intraTotal(taxable, 500)
	out, err := w.billHandler("29").Handle(w.t.Context(), cmd)
	require.NoError(w.t, err)
	require.EqualValues(w.t, taxable, w.bills.Bills[out.BillID].Lines()[0].TaxablePaise)
	return sup, out.BillID
}

func (w *world) issueNote(sup supplier.ID, b bill.ID, reason debitnote.Reason, line command.DebitNoteLine) (debitnote.ID, error) {
	out, err := w.noteHandler().Handle(w.t.Context(), command.IssueDebitNoteCommand{TenantID: w.tenantID, Actor: w.actor,
		SupplierID: sup.String(), BillID: b.String(), Reason: reason, Lines: []command.DebitNoteLine{line}})
	return out.NoteID, err
}

// A line whose value does not divide by its quantity is debited in pro-rata shares of its exact taxable
// value, so the notes of every unit reverse the invoice to the paisa, tax included.
func TestDebitNote_PartsSumToTheBilledLine(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, b := w.billedExact(3, 1000)
	var taxable int64
	for range 3 {
		id, err := w.issueNote(sup, b, debitnote.ReasonShort, command.DebitNoteLine{BillLineNo: 1, Qty: 1})
		require.NoError(t, err)
		taxable += w.notes.Notes[id].Taxable()
	}
	require.EqualValues(t, 1000, taxable)
	require.Zero(t, w.bills.Bills[b].Outstanding())
}

func TestDebitNote_FullReturnOfAHalfPaisaRate(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, b := w.billedExact(2, 1001)
	batch := w.batchOf(b)
	w.quarantine.held[batch] = 2
	id, err := w.issueNote(sup, b, debitnote.ReasonExpired, command.DebitNoteLine{BatchID: batch, Qty: 2})
	require.NoError(t, err)
	require.EqualValues(t, 1001, w.notes.Notes[id].Taxable())
	require.Zero(t, w.bills.Bills[b].Outstanding())
}

// A rate difference is at most what is left of the line's taxable value, not quantity times the rounded rate.
func TestDebitNote_RateDifferenceCappedAtTheLine(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, b := w.billedExact(2, 1001)
	_, err := w.issueNote(sup, b, debitnote.ReasonRateDifference, command.DebitNoteLine{BillLineNo: 1, Qty: 2, RatePaise: 501})
	require.ErrorIs(t, err, debitnote.ErrInvalid)
	_, err = w.issueNote(sup, b, debitnote.ReasonRateDifference, command.DebitNoteLine{BillLineNo: 1, Qty: 2, RatePaise: 500})
	require.NoError(t, err)
	_, err = w.issueNote(sup, b, debitnote.ReasonRateDifference, command.DebitNoteLine{BillLineNo: 1, Qty: 1, RatePaise: 2})
	require.ErrorIs(t, err, debitnote.ErrInvalid, "1 paisa of the line is left")
}
