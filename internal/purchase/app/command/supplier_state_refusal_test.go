package command_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// statelessPacker is a packing supplier an import landed with neither a GSTIN nor a State.
func (w *world) statelessPacker() supplier.ID {
	w.t.Helper()
	s, err := supplier.NewImported(supplier.NewInput{ID: supplier.ID(newID()), TenantID: w.tenantID, Actor: w.actor, Now: fixedNow,
		Details: supplier.Details{Name: "Quiet Cartons", Kind: supplier.KindPacking}},
		bulkimport.Origin{ImportID: uuid.New(), SourceKey: "S-QUIET"})
	require.NoError(w.t, err)
	require.NoError(w.t, w.suppliers.Add(w.t.Context(), s))
	return s.ID()
}

func requireStateGap(t *testing.T, sup supplier.ID, err error) {
	t.Helper()
	gap, ok := errors.AsType[*completeness.MissingError](err)
	require.True(t, ok, "err = %v", err)
	require.Equal(t, completeness.MissingError{Kind: completeness.KindSupplier, RecordID: sup.String(), RecordName: "Quiet Cartons",
		Field: "state", Action: completeness.ActionPurchasing}, *gap)
}

// Goods come in from a supplier without its state (a state is no licence), but no bill is posted
// against it until a person sets the state: the bill takes its tax heads from it.
func TestPostBillHandler_ASupplierWithoutItsStateIsTheGap(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := w.statelessPacker()
	grn, err := w.grnHandler().Handle(t.Context(), command.PostGoodsReceiptCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(),
		SupplierRef: "CH/9", ReceivedOn: fixedNow, Lines: []command.ReceiptLine{
			{Kind: goodsreceipt.LineMaterial, ItemID: w.carton(0).String(), RatePaise: 1000, ReceivedQty: 10}}})
	require.NoError(t, err, "a receipt does not need the state")

	_, err = w.billHandler("29").Handle(t.Context(), command.PostBillCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(),
		InvoiceNo: "QC-1", BillDate: time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC), InvoiceTotalPaise: 10_000,
		Lines: []command.BillLine{{GRNID: grn.ReceiptID.String(), GRNLineNo: 1, Qty: 10}}})
	requireStateGap(t, sup, err)
	require.Empty(t, w.bills.Bills)
}

func TestIssueDebitNoteHandler_ASupplierWithoutItsStateIsTheGap(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := w.statelessPacker()
	batch := newID()
	w.quarantine.held[batch] = 1
	_, err := w.noteHandler().Handle(t.Context(), command.IssueDebitNoteCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(),
		Reason: debitnote.ReasonDamaged, Lines: []command.DebitNoteLine{{BatchID: batch, Qty: 1}}})
	requireStateGap(t, sup, err)
	_, err = w.noteHandler().Handle(t.Context(), command.IssueDebitNoteCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(),
		Reason: debitnote.ReasonShort, BillID: newID(), Lines: []command.DebitNoteLine{{BillLineNo: 1, Qty: 1}}})
	requireStateGap(t, sup, err)
	require.Empty(t, w.notes.Notes)
}

// ITC-04 reports a job worker's state: no challan goes to one without it.
func TestSendJobWorkHandler_AJobWorkerWithoutItsStateIsTheGap(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	worker := w.statelessPacker()
	carton := w.carton(100)
	_, err := w.sendHandler().Handle(t.Context(), command.SendJobWorkCommand{TenantID: w.tenantID, Actor: w.actor, JobWorkerID: worker.String(),
		ChallanDate: fixedNow, Lines: []command.JobWorkLine{{MaterialID: carton.String(), QtySent: 10, ValuePaise: 1000}}})
	requireStateGap(t, worker, err)
	require.EqualValues(t, 100, w.materials.Materials[carton].OnHand())
	require.Empty(t, w.challans.Challans)
}
