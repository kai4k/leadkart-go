package command_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
)

// A discounted bill line is debited at what the company paid per unit, not at the invoice's gross rate:
// both the returned-batch line and the bill-line note.
func TestDebitNote_ValuesAtNetUnitRate(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, grn := w.received()
	cmd := w.billCmd(sup, grn, 40, 0)
	cmd.Lines[0].TradeDiscountBps = 1000 // 5000 gross, 4500 net
	cmd.InvoiceTotalPaise = intraTotal(40*4500, 500)
	posted, err := w.billHandler("29").Handle(t.Context(), cmd)
	require.NoError(t, err)
	b := posted.BillID
	batch := w.batchOf(b)
	w.quarantine.held[batch] = 10

	returned, err := w.noteHandler().Handle(t.Context(), command.IssueDebitNoteCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(), BillID: b.String(),
		Reason: debitnote.ReasonExpired, Lines: []command.DebitNoteLine{{BatchID: batch, Qty: 10}}})
	require.NoError(t, err)
	require.EqualValues(t, 4500, w.notes.Notes[returned.NoteID].Lines()[0].RatePaise)

	over := command.IssueDebitNoteCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(), BillID: b.String(),
		Reason: debitnote.ReasonRateDifference, Lines: []command.DebitNoteLine{{BillLineNo: 1, Qty: 1, RatePaise: 4501}}}
	_, err = w.noteHandler().Handle(t.Context(), over)
	require.ErrorIs(t, err, debitnote.ErrInvalid, "a rate difference is at most the net rate")

	short, err := w.noteHandler().Handle(t.Context(), command.IssueDebitNoteCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(), BillID: b.String(),
		Reason: debitnote.ReasonShort, Lines: []command.DebitNoteLine{{BillLineNo: 1, Qty: 2}}})
	require.NoError(t, err)
	require.EqualValues(t, 4500, w.notes.Notes[short.NoteID].Lines()[0].RatePaise)
}
