package command_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/jobwork"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/material"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

func (w *world) payHandler(cashAlready int64) command.RecordPaymentHandler {
	return command.NewRecordPaymentHandler(w.uow, w.money, w.parties, w.payments, w.apps, w.bills, w.openings, w.suppliers, fakeCash{paid: cashAlready}, w.nums, clock,
		func() payment.ID { return payment.ID(newID()) }, newAppID)
}

// billed posts a bill of 40 units (taxable 200000 + 5% = 210000) and returns it.
func (w *world) billed() (supplier.ID, bill.ID) {
	w.t.Helper()
	sup, grn := w.received()
	out, err := w.billHandler("29").Handle(w.t.Context(), w.billCmd(sup, grn, 40, 0))
	require.NoError(w.t, err)
	return sup, out.BillID
}

// pay is a payment of amount to sup, paid today, with a reference of its own (a company never records one twice).
func (w *world) pay(sup supplier.ID, amount int64, method payment.Method, lines ...creditapplication.Line) command.RecordPaymentCommand {
	return command.RecordPaymentCommand{TenantID: w.tenantID, Actor: w.actor, Author: creditapplication.Author{MembershipID: w.actor}, SupplierID: sup.String(), AmountPaise: amount, Method: method,
		Reference: "UTR-" + newID(), PaidOn: fixedNow, Applications: lines}
}

func TestRecordPaymentHandler_BillWiseAllocationAndAdvance(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, b := w.billed()
	h := w.payHandler(0)

	out, err := h.Handle(t.Context(), w.pay(sup, 300000, payment.MethodNEFT, toBill(b.String(), 100000)))
	require.NoError(t, err)
	require.Equal(t, "PAY-0001", out.Number)
	require.EqualValues(t, 110000, w.bills.Bills[b].Outstanding())
	require.EqualValues(t, 200000, w.payments.Payments[out.PaymentID].OnAccountPaise(), "what is not allocated is an advance on account")
}

func TestRecordPaymentHandler_NeverMoreThanTheBillOwes(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, b := w.billed()
	h := w.payHandler(0)
	_, err := h.Handle(t.Context(), w.pay(sup, 210001, payment.MethodNEFT, toBill(b.String(), 210001)))
	requireLineError(t, err, 0, "amount_paise", creditapplication.ErrExceedsOutstanding)
	require.ErrorIs(t, err, bill.ErrExceedsOutstanding, "the bill's own refusal is kept as the cause")
	require.EqualValues(t, 210000, w.bills.Bills[b].Outstanding())
	// that a refusal writes no payment is TestRecordPayment_RefusalWritesNothing's to prove: the payment is written
	// before its lines are settled, and these fakes have no rollback (ruling F7)

	_, err = h.Handle(t.Context(), w.pay(sup, 210000, payment.MethodNEFT, toBill(b.String(), 210000)))
	require.NoError(t, err)
	_, err = h.Handle(t.Context(), w.pay(sup, 1, payment.MethodNEFT, toBill(b.String(), 1)))
	requireLineError(t, err, 0, "target_id", creditapplication.ErrTargetNotOpen) // a settled bill takes nothing more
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

	_, err = h.Handle(t.Context(), w.pay(other, 100, payment.MethodNEFT, toBill(b.String(), 100)))
	requireLineError(t, err, 0, "target_id", creditapplication.ErrNotSameParty)
	_, err = h.Handle(t.Context(), w.pay(sup, 100, payment.MethodNEFT, toBill(newID(), 100)))
	requireLineError(t, err, 0, "target_id", bill.ErrNotFound)
	_, err = h.Handle(t.Context(), w.pay(sup, 50, payment.MethodNEFT, toBill(b.String(), 100)))
	require.ErrorIs(t, err, payment.ErrInvalid, "allocations above the payment")
	_, err = h.Handle(t.Context(), w.pay(supplier.ID(newID()), 100, payment.MethodNEFT))
	require.ErrorIs(t, err, supplier.ErrNotFound)

	// a bill held for a rate variance takes no payment
	heldCmd := w.billCmd(sup, grn, 10, 5400)
	heldCmd.InvoiceNo = "INV/0099"
	held, err := w.billHandler("29").Handle(t.Context(), heldCmd)
	require.NoError(t, err)
	_, err = h.Handle(t.Context(), w.pay(sup, 100, payment.MethodNEFT, toBill(held.BillID.String(), 100)))
	requireLineError(t, err, 0, "target_id", creditapplication.ErrTargetNotOpen)
	require.NotErrorIs(t, err, bill.ErrNeedsReview, "a held bill answers target_not_open in an application")
	require.Empty(t, w.apps.Rows)
}

func toBill(id string, amount int64) creditapplication.Line {
	return creditapplication.Line{TargetKind: creditapplication.TargetBill, TargetID: id, AmountPaise: amount}
}

func toOpening(id string, amount int64) creditapplication.Line {
	return creditapplication.Line{TargetKind: creditapplication.TargetOpening, TargetID: id, AmountPaise: amount}
}

// The applications a payment is entered with are each of a known target kind (the wire names a bill or an
// opening payable, exactly one), a uuid and a positive amount, no target twice and at most
// settlement.MaxApplications; anything else is refused before a row is touched.
func TestRecordPaymentHandler_ApplicationsOfTheWrongShape(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, b := w.billed()
	h := w.payHandler(0)
	tooMany := make([]creditapplication.Line, settlement.MaxApplications+1)
	for i := range tooMany {
		tooMany[i] = toBill(newID(), 1)
	}
	for name, lines := range map[string][]creditapplication.Line{
		"no target kind":    {{TargetID: b.String(), AmountPaise: 10}},
		"not a uuid":        {toBill("b-1", 10)},
		"nothing applied":   {toBill(b.String(), 0)},
		"one bill twice":    {toBill(b.String(), 10), toBill(b.String(), 10)},
		"too many":          tooMany,
		"a negative amount": {toBill(b.String(), -10)},
	} {
		_, err := h.Handle(t.Context(), w.pay(sup, 100000, payment.MethodNEFT, lines...))
		require.ErrorIs(t, err, creditapplication.ErrInvalid, name)
	}
	require.EqualValues(t, 210000, w.bills.Bills[b].Outstanding())
	require.Empty(t, w.payments.Payments)

	_, err := h.Handle(t.Context(), w.pay(sup, 100000, payment.MethodNEFT, toBill(b.String(), 10), toOpening(b.String(), 10)))
	require.ErrorIs(t, err, openingpayable.ErrNotFound, "a bill and an opening of one id are two targets")
}

func TestRecordPaymentHandler_CashOverTheLimitWarns(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, b := w.billed()
	// 9,000 rupees already paid in cash today; this payment takes the day over 10,000
	out, err := w.payHandler(900000).Handle(t.Context(), w.pay(sup, 150000, payment.MethodCash, toBill(b.String(), 150000)))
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
	return command.NewIssueDebitNoteHandler(w.uow, w.money, w.notes, w.bills, w.receipts, w.suppliers, fakeCompany{state: "29"}, w.quarantine, w.nums, clock,
		func() debitnote.ID { return debitnote.ID(newID()) })
}

// batchOf is the Inventory batch the bill's first receipt line went into.
func (w *world) batchOf(b bill.ID) string {
	l := w.bills.Bills[b].Lines()[0]
	return w.receipts.Receipts[goodsreceipt.ID(l.GRNID)].Lines()[l.GRNLineNo-1].BatchID
}

// PUR-I6: a return is stamped from the receipt line its batch came in on (rate, HSN, GST), its tax is
// split by head, and the bill comes down by the value with GST.
func TestIssueDebitNoteHandler_ExpiredGoodsGoBackAndLowerTheBill(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, b := w.billed()
	batch := w.batchOf(b)
	w.quarantine.held[batch] = 15
	out, err := w.noteHandler().Handle(t.Context(), command.IssueDebitNoteCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(), BillID: b.String(),
		Reason: debitnote.ReasonExpired, Lines: []command.DebitNoteLine{
			{ProductID: w.productID, BatchID: batch, Qty: 10},
			{BatchID: batch, Qty: 5},
		}})
	require.NoError(t, err)
	require.Equal(t, "DN-0001", out.Number)
	require.Equal(t, debitnote.StatusPending, out.Status, "a goods return waits for Inventory")
	require.Equal(t, debitnote.StatusPending, w.notes.Notes[out.NoteID].Status())
	require.EqualValues(t, 15, w.quarantine.held[batch], "the check does not take units; Inventory does")
	n := w.notes.Notes[out.NoteID]
	l := n.Lines()[0]
	require.EqualValues(t, 5000, l.RatePaise, "the rate is the bill's, not the client's")
	require.Equal(t, 500, l.GSTRateBps)
	require.Equal(t, w.productID, l.ProductID)
	cgst, sgst, igst := n.Heads()
	require.EqualValues(t, 1875, cgst)
	require.EqualValues(t, 1875, sgst)
	require.Zero(t, igst)
	// 15 x 50.00 = 750.00 + 5% = 787.50 comes off the bill
	require.EqualValues(t, 210000-78750, w.bills.Bills[b].Outstanding())
	require.EqualValues(t, 78750, w.bills.Bills[b].Debited())
}

func TestIssueDebitNoteHandler_RefusalsWriteNothing(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, b := w.billed()
	h := w.noteHandler()
	batch := w.batchOf(b)
	goods := []command.DebitNoteLine{{BatchID: batch, Qty: 1}}

	w.quarantine.held[batch] = 0
	_, err := h.Handle(t.Context(), command.IssueDebitNoteCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(), Reason: debitnote.ReasonDamaged, Lines: goods})
	require.ErrorIs(t, err, command.ErrNotQuarantined, "only quarantined units go back")
	require.Empty(t, w.notes.Notes)
	w.quarantine.held[batch] = 1

	// a batch that did not come in from this supplier, and a product that is not the batch's
	_, err = h.Handle(t.Context(), command.IssueDebitNoteCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(), Reason: debitnote.ReasonDamaged,
		Lines: []command.DebitNoteLine{{BatchID: newID(), Qty: 1}}})
	require.ErrorIs(t, err, command.ErrBatchNotOfSupplier)
	other := w.manufacturer("27AAAPL1234C1Z5")
	_, err = h.Handle(t.Context(), command.IssueDebitNoteCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: other.String(), Reason: debitnote.ReasonDamaged, Lines: goods})
	require.ErrorIs(t, err, command.ErrBatchNotOfSupplier, "supplier A's batch cannot go back on a note to supplier B")
	_, err = h.Handle(t.Context(), command.IssueDebitNoteCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(), Reason: debitnote.ReasonDamaged,
		Lines: []command.DebitNoteLine{{BatchID: batch, ProductID: newID(), Qty: 1}}})
	require.ErrorIs(t, err, command.ErrItemMismatch)

	// a rate difference states a difference of at most the billed rate, on a line of the note's bill
	diff := []command.DebitNoteLine{{BillLineNo: 1, Qty: 40, RatePaise: 5001}}
	_, err = h.Handle(t.Context(), command.IssueDebitNoteCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(), BillID: b.String(), Reason: debitnote.ReasonRateDifference, Lines: diff})
	require.ErrorIs(t, err, debitnote.ErrInvalid)
	_, err = h.Handle(t.Context(), command.IssueDebitNoteCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(), Reason: debitnote.ReasonShort,
		Lines: []command.DebitNoteLine{{BillLineNo: 1, Qty: 1}}})
	require.ErrorIs(t, err, command.ErrBillLineRequired, "a short note names its bill")
	require.Empty(t, w.notes.Notes)

	_, err = h.Handle(t.Context(), command.IssueDebitNoteCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: w.packingMaker("27").String(), BillID: b.String(), Reason: debitnote.ReasonRateDifference,
		Lines: []command.DebitNoteLine{{BillLineNo: 1, Qty: 1, RatePaise: 1}}})
	require.ErrorIs(t, err, command.ErrBillNotOfSupplier)
}

func TestRecordCreditNoteHandler_RecordsTheSuppliersReference(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, b := w.billed()
	out, err := w.noteHandler().Handle(t.Context(), command.IssueDebitNoteCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(), BillID: b.String(),
		Reason: debitnote.ReasonShort, Lines: []command.DebitNoteLine{{Description: "short supply", BillLineNo: 1, Qty: 2}}})
	require.NoError(t, err)
	require.Equal(t, debitnote.StatusIssued, out.Status, "a short note has no stock lines and is issued at once")
	// 2 x 50.00 (the billed rate) + 2.5% + 2.5%
	require.EqualValues(t, 10500, w.notes.Notes[out.NoteID].Amount())

	h := command.NewRecordCreditNoteHandler(w.notes, clock)
	_, err = h.Handle(t.Context(), command.RecordCreditNoteCommand{TenantID: w.tenantID, NoteID: out.NoteID, CreditRef: "CN/22"})
	require.NoError(t, err)
	require.Equal(t, "CN/22", w.notes.Notes[out.NoteID].SupplierCreditRef())
	_, err = h.Handle(t.Context(), command.RecordCreditNoteCommand{TenantID: w.tenantID, NoteID: out.NoteID, CreditRef: " "})
	require.ErrorIs(t, err, debitnote.ErrInvalid)
	_, err = h.Handle(t.Context(), command.RecordCreditNoteCommand{TenantID: w.tenantID, NoteID: out.NoteID, CreditRef: "CN/99"})
	require.ErrorIs(t, err, debitnote.ErrCreditNoteRecorded, "PUR-M11: an earlier number is never overwritten")
}

func (w *world) sendHandler() command.SendJobWorkHandler {
	return command.NewSendJobWorkHandler(w.uow, fakeMaterialLock{}, w.challans, w.materials, w.suppliers, w.nums, clock,
		func() jobwork.ID { return jobwork.ID(newID()) }, newID)
}

func (w *world) receiveBackHandler() command.ReceiveJobWorkHandler {
	return command.NewReceiveJobWorkHandler(w.uow, fakeMaterialLock{}, w.challans, w.materials, w.receipts, clock, newID)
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

// PUR-I9: a challan line carries the GST rate and the type of goods; a receipt carries the nature of the
// job work and losses come off the balance (not back into stock). PUR-M10: a goods receipt named on it
// must be the job worker's.
func TestReceiveJobWorkHandler_ITC04FactsAndTheReceiptLink(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	worker := w.manufacturer(gstinKA)
	carton := w.carton(1000)
	sent, err := w.sendHandler().Handle(t.Context(), command.SendJobWorkCommand{TenantID: w.tenantID, Actor: w.actor, JobWorkerID: worker.String(),
		ChallanDate: fixedNow, Lines: []command.JobWorkLine{{MaterialID: carton.String(), QtySent: 400, ValuePaise: 80000}}})
	require.NoError(t, err)
	c := w.challans.Challans[sent.ChallanID]
	require.Equal(t, 1800, c.Lines()[0].GSTRateBps, "the GST rate is stamped for ITC-04")
	require.Equal(t, jobwork.GoodsInputs, c.Lines()[0].GoodsType)

	h := w.receiveBackHandler()
	_, err = h.Handle(t.Context(), command.ReceiveJobWorkCommand{TenantID: w.tenantID, Actor: w.actor, ChallanID: sent.ChallanID, ReceivedOn: fixedNow,
		ChallanRef: "JWC-2", NatureOfJobWork: "packing", GRNID: newID(), Lines: []jobwork.ReceiptLine{{LineNo: 1, QtyLost: 5}}})
	require.ErrorIs(t, err, command.ErrReceiptNotOfJobWorker)
	_, err = h.Handle(t.Context(), command.ReceiveJobWorkCommand{TenantID: w.tenantID, Actor: w.actor, ChallanID: sent.ChallanID, ReceivedOn: fixedNow,
		ChallanRef: "JWC-2", NatureOfJobWork: "packing", Lines: []jobwork.ReceiptLine{{LineNo: 1, QtyReturned: 20, QtyLost: 5}}})
	require.NoError(t, err)
	c = w.challans.Challans[sent.ChallanID]
	require.EqualValues(t, 375, c.Lines()[0].Balance())
	require.Equal(t, "packing", c.Receipts()[0].NatureOfJobWork)
	require.EqualValues(t, 620, w.materials.Materials[carton].OnHand(), "lost material does not come back")
}
