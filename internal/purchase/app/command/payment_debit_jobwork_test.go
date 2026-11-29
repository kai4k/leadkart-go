package command_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/jobwork"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/material"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

func (w *world) payHandler(cashAlready int64) command.RecordPaymentHandler {
	return command.NewRecordPaymentHandler(w.uow, w.payments, w.bills, w.suppliers, fakeCash{paid: cashAlready}, w.nums, clock,
		func() payment.ID { return payment.ID(newID()) })
}

// billed posts a bill of 40 units (taxable 200000 + 12% = 224000) and returns it.
func (w *world) billed() (supplier.ID, bill.ID) {
	w.t.Helper()
	sup, grn := w.received()
	out, err := w.billHandler("29").Handle(w.t.Context(), w.billCmd(sup, grn, 40, 0))
	require.NoError(w.t, err)
	return sup, out.BillID
}

func (w *world) pay(sup supplier.ID, amount int64, method payment.Method, allocs ...payment.Allocation) command.RecordPaymentCommand {
	return command.RecordPaymentCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(), AmountPaise: amount, Method: method,
		Reference: "UTR1", PaidOn: fixedNow, Allocations: allocs}
}

func TestRecordPaymentHandler_BillWiseAllocationAndAdvance(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, b := w.billed()
	h := w.payHandler(0)

	out, err := h.Handle(t.Context(), w.pay(sup, 300000, payment.MethodNEFT, payment.Allocation{BillID: b.String(), AmountPaise: 100000}))
	require.NoError(t, err)
	require.Equal(t, "PAY-0001", out.Number)
	require.EqualValues(t, 124000, w.bills.Bills[b].Outstanding())
	require.EqualValues(t, 200000, w.payments.Payments[out.PaymentID].OnAccountPaise(), "what is not allocated is an advance on account")
}

func TestRecordPaymentHandler_NeverMoreThanTheBillOwes(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, b := w.billed()
	h := w.payHandler(0)
	_, err := h.Handle(t.Context(), w.pay(sup, 224001, payment.MethodNEFT, payment.Allocation{BillID: b.String(), AmountPaise: 224001}))
	require.ErrorIs(t, err, bill.ErrExceedsOutstanding)
	require.EqualValues(t, 224000, w.bills.Bills[b].Outstanding())
	require.Empty(t, w.payments.Payments, "no payment row for a refused allocation")

	_, err = h.Handle(t.Context(), w.pay(sup, 224000, payment.MethodNEFT, payment.Allocation{BillID: b.String(), AmountPaise: 224000}))
	require.NoError(t, err)
	_, err = h.Handle(t.Context(), w.pay(sup, 1, payment.MethodNEFT, payment.Allocation{BillID: b.String(), AmountPaise: 1}))
	require.ErrorIs(t, err, bill.ErrExceedsOutstanding, "a settled bill takes nothing more")
}

func TestRecordPaymentHandler_Refusals(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, grn := w.received()
	okBill, err := w.billHandler("29").Handle(t.Context(), w.billCmd(sup, grn, 40, 0))
	require.NoError(t, err)
	b := okBill.BillID
	other := w.packingMaker("27")
	h := w.payHandler(0)

	_, err = h.Handle(t.Context(), w.pay(other, 100, payment.MethodNEFT, payment.Allocation{BillID: b.String(), AmountPaise: 100}))
	require.ErrorIs(t, err, command.ErrBillNotOfSupplier)
	_, err = h.Handle(t.Context(), w.pay(sup, 100, payment.MethodNEFT, payment.Allocation{BillID: newID(), AmountPaise: 100}))
	require.ErrorIs(t, err, bill.ErrNotFound)
	_, err = h.Handle(t.Context(), w.pay(sup, 50, payment.MethodNEFT, payment.Allocation{BillID: b.String(), AmountPaise: 100}))
	require.ErrorIs(t, err, payment.ErrInvalid, "allocations above the payment")
	_, err = h.Handle(t.Context(), w.pay(supplier.ID(newID()), 100, payment.MethodNEFT))
	require.ErrorIs(t, err, supplier.ErrNotFound)

	// a bill held for a rate variance takes no payment
	heldCmd := w.billCmd(sup, grn, 10, 5400)
	heldCmd.InvoiceNo = "INV/0099"
	held, err := w.billHandler("29").Handle(t.Context(), heldCmd)
	require.NoError(t, err)
	_, err = h.Handle(t.Context(), w.pay(sup, 100, payment.MethodNEFT, payment.Allocation{BillID: held.BillID.String(), AmountPaise: 100}))
	require.ErrorIs(t, err, bill.ErrNeedsReview)
}

func TestRecordPaymentHandler_CashOverTheLimitWarns(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, b := w.billed()
	// 9,000 rupees already paid in cash today; this payment takes the day over 10,000
	out, err := w.payHandler(900000).Handle(t.Context(), w.pay(sup, 150000, payment.MethodCash, payment.Allocation{BillID: b.String(), AmountPaise: 150000}))
	require.NoError(t, err)
	require.Equal(t, []string{command.WarningCashOverLimit}, out.Warnings, "a warning, never a refusal")

	quiet, err := w.payHandler(0).Handle(t.Context(), w.pay(sup, 1000, payment.MethodCash))
	require.NoError(t, err)
	require.Empty(t, quiet.Warnings)
	noCash, err := w.payHandler(900000).Handle(t.Context(), w.pay(sup, 150000, payment.MethodNEFT))
	require.NoError(t, err)
	require.Empty(t, noCash.Warnings, "only cash is watched")
}

func (w *world) noteHandler() command.IssueDebitNoteHandler {
	return command.NewIssueDebitNoteHandler(w.uow, w.notes, w.bills, w.suppliers, w.stock, w.nums, clock,
		func() debitnote.ID { return debitnote.ID(newID()) })
}

func TestIssueDebitNoteHandler_ExpiredGoodsGoBackAndLowerTheBill(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, b := w.billed()
	batch := newID()
	out, err := w.noteHandler().Handle(t.Context(), command.IssueDebitNoteCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(), BillID: b.String(),
		Reason: debitnote.ReasonExpired, Lines: []debitnote.LineInput{
			{ProductID: w.productID, BatchID: batch, Qty: 10, RatePaise: 5000, GSTRateBps: 1200},
			{ProductID: w.productID, BatchID: batch, Qty: 5, RatePaise: 5000, GSTRateBps: 1200},
		}})
	require.NoError(t, err)
	require.Equal(t, "DN-0001", out.Number)
	require.Len(t, w.stock.returned, 1, "a batch on two lines goes back in one step")
	require.EqualValues(t, 15, w.stock.returned[0].Quantity)
	require.Equal(t, "DN-0001", w.stock.returned[0].Reference)
	// 15 x 50.00 = 750.00 + 12% = 840.00 comes off the bill
	require.EqualValues(t, 224000-84000, w.bills.Bills[b].Outstanding())
	require.EqualValues(t, 84000, w.bills.Bills[b].Debited())
}

func TestIssueDebitNoteHandler_RefusalsWriteNothing(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, b := w.billed()
	h := w.noteHandler()
	goods := []debitnote.LineInput{{ProductID: w.productID, BatchID: newID(), Qty: 1, RatePaise: 100}}

	w.stock.retErr = command.ErrNotQuarantined
	_, err := h.Handle(t.Context(), command.IssueDebitNoteCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(), Reason: debitnote.ReasonDamaged, Lines: goods})
	require.ErrorIs(t, err, command.ErrNotQuarantined, "only quarantined units go back")
	require.Empty(t, w.notes.Notes)
	w.stock.retErr = nil

	diff := []debitnote.LineInput{{Description: "rate above the PO", Qty: 100, RatePaise: 100000}}
	_, err = h.Handle(t.Context(), command.IssueDebitNoteCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(), BillID: b.String(), Reason: debitnote.ReasonRateDifference, Lines: diff})
	require.ErrorIs(t, err, bill.ErrExceedsOutstanding, "a note cannot take off more than the bill owes")
	require.Empty(t, w.notes.Notes)

	_, err = h.Handle(t.Context(), command.IssueDebitNoteCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: w.packingMaker("27").String(), BillID: b.String(), Reason: debitnote.ReasonRateDifference,
		Lines: []debitnote.LineInput{{Description: "x", Qty: 1, RatePaise: 1}}})
	require.ErrorIs(t, err, command.ErrBillNotOfSupplier)
}

func TestRecordCreditNoteHandler_RecordsTheSuppliersReference(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, _ := w.billed()
	out, err := w.noteHandler().Handle(t.Context(), command.IssueDebitNoteCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(),
		Reason: debitnote.ReasonShort, Lines: []debitnote.LineInput{{Description: "short supply", Qty: 2, RatePaise: 5000, GSTRateBps: 1200}}})
	require.NoError(t, err)
	require.Empty(t, w.stock.returned, "a short note has no stock lines")

	h := command.NewRecordCreditNoteHandler(w.notes, clock)
	_, err = h.Handle(t.Context(), command.RecordCreditNoteCommand{TenantID: w.tenantID, NoteID: out.NoteID, CreditRef: "CN/22"})
	require.NoError(t, err)
	require.Equal(t, "CN/22", w.notes.Notes[out.NoteID].SupplierCreditRef())
	_, err = h.Handle(t.Context(), command.RecordCreditNoteCommand{TenantID: w.tenantID, NoteID: out.NoteID, CreditRef: " "})
	require.ErrorIs(t, err, debitnote.ErrInvalid)
}

func (w *world) sendHandler() command.SendJobWorkHandler {
	return command.NewSendJobWorkHandler(w.uow, w.challans, w.materials, w.suppliers, w.nums, clock,
		func() jobwork.ID { return jobwork.ID(newID()) }, newID)
}

func (w *world) receiveBackHandler() command.ReceiveJobWorkHandler {
	return command.NewReceiveJobWorkHandler(w.uow, w.challans, w.materials, clock, newID)
}

func TestSendJobWorkHandler_MaterialLeavesStockAndTheChallanKeepsTheBalance(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	worker := w.manufacturer(gstinKA)
	carton := w.carton(1000)

	out, err := w.sendHandler().Handle(t.Context(), command.SendJobWorkCommand{TenantID: w.tenantID, Actor: w.actor, JobWorkerID: worker.String(),
		ChallanDate: fixedNow, Purpose: "packing of LOT-1", Lines: []command.JobWorkLine{{MaterialID: carton.String(), QtySent: 400, ValuePaise: 80000}}})
	require.NoError(t, err)
	require.Equal(t, "JW-0001", out.Number)
	require.EqualValues(t, 600, w.materials.Materials[carton].OnHand())
	c := w.challans.Challans[out.ChallanID]
	require.Equal(t, "NOS", c.Lines()[0].UQC, "the unit of quantity is stamped from the material")
	require.Equal(t, "4819", c.Lines()[0].HSN)
	require.EqualValues(t, 400, c.Lines()[0].Balance())

	// cannot send what is not on hand
	_, err = w.sendHandler().Handle(t.Context(), command.SendJobWorkCommand{TenantID: w.tenantID, Actor: w.actor, JobWorkerID: worker.String(),
		ChallanDate: fixedNow, Lines: []command.JobWorkLine{{MaterialID: carton.String(), QtySent: 601}}})
	require.ErrorIs(t, err, material.ErrInsufficientStock)
	require.EqualValues(t, 600, w.materials.Materials[carton].OnHand())
	require.Len(t, w.challans.Challans, 1)
}

func TestReceiveJobWorkHandler_ReturnedMaterialComesBackConsumedDoesNot(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	worker := w.manufacturer(gstinKA)
	carton := w.carton(1000)
	sent, err := w.sendHandler().Handle(t.Context(), command.SendJobWorkCommand{TenantID: w.tenantID, Actor: w.actor, JobWorkerID: worker.String(),
		ChallanDate: fixedNow, Lines: []command.JobWorkLine{{MaterialID: carton.String(), QtySent: 400, ValuePaise: 80000}}})
	require.NoError(t, err)

	h := w.receiveBackHandler()
	_, err = h.Handle(t.Context(), command.ReceiveJobWorkCommand{TenantID: w.tenantID, Actor: w.actor, ChallanID: sent.ChallanID, ReceivedOn: fixedNow,
		ChallanRef: "JWC-1", FGDescription: "Tab X 10s", FGQty: 350, Lines: []jobwork.ReceiptLine{{LineNo: 1, QtyReturned: 30, QtyConsumed: 350}}})
	require.NoError(t, err)
	require.EqualValues(t, 630, w.materials.Materials[carton].OnHand(), "only the returned material is stock again")
	c := w.challans.Challans[sent.ChallanID]
	require.EqualValues(t, 20, c.Lines()[0].Balance())
	require.Equal(t, jobwork.StateOpen, c.State())

	_, err = h.Handle(t.Context(), command.ReceiveJobWorkCommand{TenantID: w.tenantID, Actor: w.actor, ChallanID: sent.ChallanID, ReceivedOn: fixedNow,
		Lines: []jobwork.ReceiptLine{{LineNo: 1, QtyReturned: 21}}})
	require.ErrorIs(t, err, jobwork.ErrOverReceived)
	require.EqualValues(t, 630, w.materials.Materials[carton].OnHand(), "a refused receipt restocks nothing")

	_, err = h.Handle(t.Context(), command.ReceiveJobWorkCommand{TenantID: w.tenantID, Actor: w.actor, ChallanID: sent.ChallanID, ReceivedOn: fixedNow.Add(time.Hour),
		Lines: []jobwork.ReceiptLine{{LineNo: 1, QtyReturned: 20}}})
	require.NoError(t, err)
	require.Equal(t, jobwork.StateClosed, w.challans.Challans[sent.ChallanID].State())
	_, err = h.Handle(t.Context(), command.ReceiveJobWorkCommand{TenantID: w.tenantID, Actor: w.actor, ChallanID: sent.ChallanID, ReceivedOn: fixedNow,
		Lines: []jobwork.ReceiptLine{{LineNo: 1, QtyReturned: 1}}})
	require.ErrorIs(t, err, jobwork.ErrClosed)
}
