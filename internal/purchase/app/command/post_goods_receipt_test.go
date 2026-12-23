package command_test

import (
	"context"
	"errors"
	"fmt"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/material"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/purchaseorder"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

type callLog []string

type recordingLock struct{ calls *callLog }

func (l recordingLock) LockMaterials(context.Context, tenancy.ID) error {
	*l.calls = append(*l.calls, "lock")
	return nil
}

type recordingMaterials struct {
	material.Repository
	calls *callLog
}

func (r recordingMaterials) GetByID(ctx context.Context, tenantID tenancy.ID, id material.ID) (*material.Material, error) {
	*r.calls = append(*r.calls, "read")
	return r.Repository.GetByID(ctx, tenantID, id)
}

func (r recordingMaterials) UpdateByID(ctx context.Context, tenantID tenancy.ID, id material.ID, fn func(*material.Material) (bool, error)) error {
	*r.calls = append(*r.calls, "write")
	return r.Repository.UpdateByID(ctx, tenantID, id, fn)
}

// The company's packing-material lock is taken before any material row is read or written.
func TestPostGoodsReceipt_TakesTheMaterialLockBeforeAnyMaterial(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, carton := w.packingMaker("29"), w.carton(0)
	var calls callLog
	h := command.NewPostGoodsReceiptHandler(w.uow, recordingLock{&calls}, w.receipts, w.orders, w.suppliers,
		recordingMaterials{Repository: w.materials, calls: &calls}, w.products, w.judge, w.nums, w.limits, clock,
		func() goodsreceipt.ID { return goodsreceipt.ID(newID()) }, newID)
	_, err := h.Handle(t.Context(), command.PostGoodsReceiptCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(),
		SupplierRef: "DC-1", ReceivedOn: fixedNow,
		Lines: []command.ReceiptLine{{Kind: goodsreceipt.LineMaterial, ItemID: carton.String(), ReceivedQty: 10, RatePaise: 200}}})
	require.NoError(t, err)
	require.NotEmpty(t, calls)
	require.Equal(t, "lock", calls[0])
	require.Contains(t, calls, "write")
}

var (
	mfgDate    = time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	expiryDate = time.Date(2028, 8, 31, 0, 0, 0, 0, time.UTC)
)

func (w *world) grnHandler() command.PostGoodsReceiptHandler {
	return command.NewPostGoodsReceiptHandler(w.uow, fakeMaterialLock{}, w.receipts, w.orders, w.suppliers, w.materials, w.products, w.judge, w.nums, w.limits, clock,
		func() goodsreceipt.ID { return goodsreceipt.ID(newID()) }, newID)
}

// placedOrder raises and places a PO for 100 + 10 free of the product and 500 cartons.
func (w *world) placedOrder(sup supplier.ID, carton material.ID) purchaseorder.ID {
	w.t.Helper()
	create, change := w.orderHandlers()
	out, err := create.Handle(w.t.Context(), command.CreatePurchaseOrderCommand{TenantID: w.tenantID, Actor: w.actor, POHeader: command.POHeader{
		SupplierID: sup.String(), Lines: []command.POLine{
			{Kind: purchaseorder.LineProduct, ItemID: w.productID, OrderedQty: 100, FreeQty: 10, RatePaise: 5000},
			{Kind: purchaseorder.LineMaterial, ItemID: carton.String(), OrderedQty: 500, RatePaise: 200},
		}}})
	require.NoError(w.t, err)
	_, err = change.Handle(w.t.Context(), command.ChangePurchaseOrderCommand{TenantID: w.tenantID, OrderID: out.OrderID, Change: command.POPlace})
	require.NoError(w.t, err)
	return out.OrderID
}

func (w *world) medicineLine(poLine int, qty, free, rejected int64) command.ReceiptLine {
	return command.ReceiptLine{Kind: goodsreceipt.LineProduct, ItemID: w.productID, POLineNo: poLine, BatchNumber: "LOT-1", MfgDate: mfgDate,
		ExpiryDate: expiryDate, MRPPaise: 12000, ReceivedQty: qty, FreeQty: free, RejectedQty: rejected}
}

func TestPostGoodsReceiptHandler_AgainstAnOrderAsksInventoryAndLocksTheOrder(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := w.manufacturer(gstinKA)
	carton := w.carton(0)
	po := w.placedOrder(sup, carton)
	w.judge.warnings = []string{"past_sellable_cutoff"}

	out, err := w.grnHandler().Handle(t.Context(), command.PostGoodsReceiptCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(),
		PurchaseOrderID: po.String(), SupplierRef: "CH-991", ReceivedOn: fixedNow, Lines: []command.ReceiptLine{
			w.medicineLine(1, 60, 6, 3),
			{Kind: goodsreceipt.LineMaterial, ItemID: carton.String(), POLineNo: 2, ReceivedQty: 500},
		}})
	require.NoError(t, err)
	require.Equal(t, "GRN-0001", out.Number)
	require.Equal(t, goodsreceipt.StatusPending, out.Status)
	require.Equal(t, []string{"past_sellable_cutoff"}, out.Warnings, "the judge's warnings answer the post")

	// the judge was asked about the medicine only, as accepted + free units (never the rejected), at the landed rate
	require.Len(t, w.judge.asked, 1)
	require.Len(t, w.judge.asked[0], 1)
	got := w.judge.asked[0][0]
	require.Equal(t, 1, got.LineNo)
	require.EqualValues(t, 66, got.Quantity)
	require.EqualValues(t, 4545, got.LandedRatePaise, "5000 x 60 / 66, rounded half up")
	require.Equal(t, "Sun Remedies", got.ManufacturerName)
	require.Equal(t, "MFG/KA/123", got.ManufacturingLicenceNumber)

	// the receipt is saved Pending: no batch yet, and the rejected units are on it
	grn := w.receipts.Receipts[out.ReceiptID]
	require.Equal(t, goodsreceipt.StatusPending, grn.Status())
	require.Empty(t, grn.Lines()[0].BatchID)
	require.EqualValues(t, 3, grn.Lines()[0].RejectedQty)
}

// The order is the semantic lock of a pending receipt: its quantities are applied at post, the packing material waits
// for Inventory's yes (design X4E §3).
func TestPostGoodsReceipt_PendingAppliesTheOrderNotTheMaterials(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := w.manufacturer(gstinKA)
	carton := w.carton(0)
	po := w.placedOrder(sup, carton)

	out, err := w.grnHandler().Handle(t.Context(), command.PostGoodsReceiptCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(),
		PurchaseOrderID: po.String(), SupplierRef: "CH-991", ReceivedOn: fixedNow, Lines: []command.ReceiptLine{
			w.medicineLine(1, 60, 6, 3),
			{Kind: goodsreceipt.LineMaterial, ItemID: carton.String(), POLineNo: 2, ReceivedQty: 500},
		}})
	require.NoError(t, err)
	require.Equal(t, goodsreceipt.StatusPending, out.Status)

	require.Equal(t, purchaseorder.StatePartReceived, w.orders.Orders[po].State(), "line 1 part received, line 2 full")
	l1, _ := w.orders.Orders[po].Line(1)
	require.EqualValues(t, 60, l1.ReceivedQty)
	require.EqualValues(t, 6, l1.ReceivedFreeQty)
	require.Zero(t, w.materials.Materials[carton].OnHand(), "the cartons come in with Inventory's confirmation, not before")
	require.Empty(t, w.materials.Ledger[carton])
}

func TestPostGoodsReceiptHandler_OverReceiptWritesNothing(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := w.manufacturer(gstinKA)
	po := w.placedOrder(sup, w.carton(0))

	_, err := w.grnHandler().Handle(t.Context(), command.PostGoodsReceiptCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(),
		PurchaseOrderID: po.String(), SupplierRef: "CH-1", ReceivedOn: fixedNow, Lines: []command.ReceiptLine{w.medicineLine(1, 101, 10, 0)}})
	require.ErrorIs(t, err, purchaseorder.ErrOverReceipt)
	l1, _ := w.orders.Orders[po].Line(1)
	require.Zero(t, l1.ReceivedQty, "the order's quantities are untouched")
	require.Empty(t, w.receipts.Receipts)
}

func TestPostGoodsReceiptHandler_Refusals(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := w.manufacturer(gstinKA)
	carton := w.carton(0)
	po := w.placedOrder(sup, carton)
	other := w.manufacturer("27AAAPL1234C1Z5") // delivers medicine, so only the order refuses it
	h := w.grnHandler()
	base := command.PostGoodsReceiptCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(), PurchaseOrderID: po.String(),
		SupplierRef: "CH-1", ReceivedOn: fixedNow, Lines: []command.ReceiptLine{w.medicineLine(1, 10, 0, 0)}}

	wrongSupplier := base
	wrongSupplier.SupplierID = other.String()
	_, err := h.Handle(t.Context(), wrongSupplier)
	require.ErrorIs(t, err, command.ErrWrongSupplier)

	wrongItem := base
	wrongItem.Lines = []command.ReceiptLine{{Kind: goodsreceipt.LineMaterial, ItemID: carton.String(), POLineNo: 1, ReceivedQty: 1}}
	_, err = h.Handle(t.Context(), wrongItem)
	require.ErrorIs(t, err, command.ErrItemMismatch, "line 1 of the order is the medicine")

	noOrderLine := base
	noOrderLine.Lines = []command.ReceiptLine{w.medicineLine(0, 10, 0, 0)}
	_, err = h.Handle(t.Context(), noOrderLine)
	require.ErrorIs(t, err, command.ErrItemMismatch)

	w.judge.refuse = map[int]command.LineVerdict{1: {Code: string(goodsreceipt.FailureBatchMismatch)}}
	_, err = h.Handle(t.Context(), base)
	require.ErrorIs(t, err, command.ErrBatchMismatch, "Inventory's refusal surfaces")

	// a code outside the closed list is a contract bug between the modules: an internal error, never a refusal
	w.judge.refuse = map[int]command.LineVerdict{1: {Code: "from_the_future"}}
	_, err = h.Handle(t.Context(), base)
	require.Error(t, err)
	require.NotErrorIs(t, err, command.ErrBatchInvalid)
	require.Contains(t, err.Error(), "unknown code")
	w.judge.refuse = nil

	// a packing supplier delivers no medicine: the line is refused on its item (controller ruling 3,
	// fix round 2), not as a missing licence
	packing := base
	packing.PurchaseOrderID, packing.SupplierID = "", w.packingMaker("29").String()
	_, err = h.Handle(t.Context(), packing)
	lineErr, ok := errors.AsType[*command.LineError](err)
	require.True(t, ok, "got %v", err)
	require.Equal(t, command.LineError{Index: 0, Field: "item_id", Code: command.CodeSupplierKindCannotSupplyMedicine}, *lineErr)

	// a medicine from a trader without its drug licence is not received: the one missing_field problem
	// names the supplier and the licence (controller ruling c2)
	noLicence := w.importedTrader("")
	direct := base
	direct.PurchaseOrderID, direct.SupplierID = "", noLicence.String()
	_, err = h.Handle(t.Context(), direct)
	missing, ok := errors.AsType[*completeness.MissingError](err)
	require.True(t, ok, "got %v", err)
	require.Equal(t, completeness.MissingError{Kind: completeness.KindSupplier, RecordID: noLicence.String(), RecordName: "Trade House",
		Field: supplier.FieldDrugLicence, Action: completeness.ActionReceivingGoods}, *missing)

	cancelled := w.placedOrder(sup, carton)
	_, change := w.orderHandlers()
	_, err = change.Handle(t.Context(), command.ChangePurchaseOrderCommand{TenantID: w.tenantID, OrderID: cancelled, Change: command.POCancel, Reason: "x"})
	require.NoError(t, err)
	onCancelled := base
	onCancelled.PurchaseOrderID = cancelled.String()
	_, err = h.Handle(t.Context(), onCancelled)
	require.ErrorIs(t, err, purchaseorder.ErrNotReceivable)
}

func TestPostGoodsReceiptHandler_WithoutAnOrderTakesStockFromTheMasters(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := w.manufacturer(gstinKA)
	out, err := w.grnHandler().Handle(t.Context(), command.PostGoodsReceiptCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(),
		SupplierRef: "INV-7", ReceivedOn: fixedNow, Lines: []command.ReceiptLine{
			{Kind: goodsreceipt.LineProduct, ItemID: w.productID, BatchNumber: "LOT-9", MfgDate: mfgDate, ExpiryDate: expiryDate, MRPPaise: 9000, RatePaise: 4000, ReceivedQty: 20},
		}})
	require.NoError(t, err)
	l := w.receipts.Receipts[out.ReceiptID].Lines()[0]
	require.Equal(t, "Paracetamol 500", l.Description)
	require.Equal(t, 500, l.GSTRateBps)
	require.Len(t, w.judge.asked, 1)
	require.Equal(t, goodsreceipt.StatusPending, w.receipts.Receipts[out.ReceiptID].Status())

	// everything rejected: it is recorded and received at once; nothing enters stock, so Inventory is not asked
	w.judge.asked = nil
	_, err = w.grnHandler().Handle(t.Context(), command.PostGoodsReceiptCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(),
		SupplierRef: "INV-8", ReceivedOn: fixedNow, Lines: []command.ReceiptLine{
			{Kind: goodsreceipt.LineProduct, ItemID: w.productID, BatchNumber: "LOT-10", MfgDate: mfgDate, ExpiryDate: expiryDate, RatePaise: 4000, RejectedQty: 5},
		}})
	require.NoError(t, err)
	require.Empty(t, w.judge.asked)
}

// PUR-I7: the same delivery (supplier, challan, line) is booked once, whichever team books it; the refusal
// names the receipt that booked it. Another challan, or another batch of the same order line, is booked.
func TestPostGoodsReceiptHandler_SameDeliveryIsBookedOnce(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := w.manufacturer(gstinKA)
	po := w.placedOrder(sup, w.carton(0))
	cmd := command.PostGoodsReceiptCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(),
		PurchaseOrderID: po.String(), SupplierRef: "CH/118", ReceivedOn: fixedNow, Lines: []command.ReceiptLine{w.medicineLine(1, 30, 0, 0)}}
	_, err := w.grnHandler().Handle(t.Context(), cmd)
	require.NoError(t, err)

	godown := cmd
	godown.Actor = memberid.ID(newID())
	godown.SupplierRef = "ch-118" // typed another way
	_, err = w.grnHandler().Handle(t.Context(), godown)
	var dup *goodsreceipt.DuplicateError
	require.ErrorAs(t, err, &dup)
	require.EqualValues(t, 1, dup.NumberSeq)
	require.Len(t, w.receipts.Receipts, 1)

	next := cmd
	next.SupplierRef = "CH/119"
	_, err = w.grnHandler().Handle(t.Context(), next)
	require.NoError(t, err, "another challan is another delivery")
}

func (w *world) billHandler(companyState string) command.PostBillHandler {
	return command.NewPostBillHandler(w.uow, w.bills, w.receipts, w.orders, w.suppliers, fakeCompany{state: companyState}, w.nums, w.limits, clock,
		func() bill.ID { return bill.ID(newID()) })
}

// confirm plays Inventory's yes for a pending receipt: every line taking units went into a batch of its own.
func (w *world) confirm(id goodsreceipt.ID) {
	w.t.Helper()
	var batches []goodsreceipt.BatchOfLine
	for _, l := range w.receipts.Receipts[id].Lines() {
		if l.Kind == goodsreceipt.LineProduct && l.ReceivedQty+l.FreeQty > 0 {
			batches = append(batches, goodsreceipt.BatchOfLine{LineNo: l.LineNo, BatchID: newID()})
		}
	}
	require.NoError(w.t, command.NewConfirmReceiptHandler(w.uow, fakeMaterialLock{}, w.receipts, w.materials, clock, newID).Handle(w.t.Context(),
		command.ConfirmReceiptCommand{TenantID: w.tenantID, ReceiptID: id, Batches: batches}))
}

// received books a receipt of 60 medicines against a fresh order and returns the supplier and the receipt.
func (w *world) received() (supplier.ID, goodsreceipt.ID) {
	w.t.Helper()
	sup := w.manufacturer(gstinKA)
	po := w.placedOrder(sup, w.carton(0))
	out, err := w.grnHandler().Handle(w.t.Context(), command.PostGoodsReceiptCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(),
		PurchaseOrderID: po.String(), SupplierRef: "CH-1", ReceivedOn: fixedNow, Lines: []command.ReceiptLine{w.medicineLine(1, 60, 0, 0)}})
	require.NoError(w.t, err)
	w.confirm(out.ReceiptID)
	return sup, out.ReceiptID
}

// billCmd bills qty of the received medicine line. rate 0 leaves the rate out (the receipt's 5000 stands).
// The invoice total is the intra-state one (5%: each head at 2.5%); an inter-state test sets its own.
func (w *world) billCmd(sup supplier.ID, grn goodsreceipt.ID, qty, rate int64) command.PostBillCommand {
	line := command.BillLine{GRNID: grn.String(), GRNLineNo: 1, Qty: qty}
	billed := int64(5000)
	if rate != 0 {
		line.RatePaise = &rate
		billed = rate
	}
	return command.PostBillCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(), InvoiceNo: "INV/0042",
		BillDate: time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC), ITCEligible: true, InvoiceTotalPaise: intraTotal(qty*billed, 500),
		Lines: []command.BillLine{line}}
}

// intraTotal is taxable plus CGST and SGST, each at half the rate rounded half up.
func intraTotal(taxable int64, rateBps int) int64 {
	head := (taxable*int64(rateBps)*2 + 20000) / 40000
	return taxable + 2*head
}

func TestPostBillHandler_ThreeWayMatchAndGSTSplit(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, grn := w.received()
	h := w.billHandler("29") // company in the supplier's state: CGST + SGST

	out, err := h.Handle(t.Context(), w.billCmd(sup, grn, 40, 0))
	require.NoError(t, err)
	require.Equal(t, "PB-0001", out.Number)
	require.Equal(t, bill.ReviewOK, out.Review)
	b := w.bills.Bills[out.BillID]
	require.EqualValues(t, 40*5000, b.Taxable(), "an empty rate takes the receipt's rate")
	require.EqualValues(t, 5000, b.Tax().CGST)
	require.EqualValues(t, 5000, b.Tax().SGST)
	require.Equal(t, goodsreceipt.PartBilled, w.receipts.Receipts[grn].Billing())
	// terms 30 days
	require.Equal(t, time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC), b.DueOn())

	// the rest of the receipt: only 20 are left to bill
	second := w.billCmd(sup, grn, 21, 0)
	second.InvoiceNo = "INV/0043"
	_, err = h.Handle(t.Context(), second)
	require.ErrorIs(t, err, goodsreceipt.ErrOverBilled)
	require.EqualValues(t, 40, w.receipts.Receipts[grn].Lines()[0].BilledQty, "a refused bill changes nothing")
	second = w.billCmd(sup, grn, 20, 0)
	second.InvoiceNo = "INV/0043"
	_, err = h.Handle(t.Context(), second)
	require.NoError(t, err)
	require.Equal(t, goodsreceipt.FullyBilled, w.receipts.Receipts[grn].Billing())
}

func TestPostBillHandler_DuplicateInvoiceIsRefused(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, grn := w.received()
	h := w.billHandler("29")
	_, err := h.Handle(t.Context(), w.billCmd(sup, grn, 10, 0))
	require.NoError(t, err)
	again := w.billCmd(sup, grn, 10, 0)
	again.InvoiceNo = "inv-0042"
	_, err = h.Handle(t.Context(), again)
	require.ErrorIs(t, err, bill.ErrDuplicate, "the same invoice, however it is typed")
}

// PUR-M4: the tolerances are the company's own: a 1% over-receipt allowance takes 101 of 100 in; a
// 10% rate tolerance accepts the bill an 8% variance would hold; a ₹5 invoice tolerance takes an
// invoice total ₹4 off the computed one.
func TestPurchaseTolerancesAreTheCompanys(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.limits = fakeTolerances{t: command.Tolerances{OverReceiptBps: 100, RateToleranceBps: 1000, InvoiceTotalTolerancePaise: 500}}
	sup := w.manufacturer(gstinKA)
	po := w.placedOrder(sup, w.carton(0))
	_, err := w.grnHandler().Handle(t.Context(), command.PostGoodsReceiptCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(),
		PurchaseOrderID: po.String(), SupplierRef: "CH-1", ReceivedOn: fixedNow, Lines: []command.ReceiptLine{w.medicineLine(1, 101, 10, 0)}})
	require.NoError(t, err, "1% over is within the company's allowance")

	w = newWorld(t)
	w.limits = fakeTolerances{t: command.Tolerances{RateToleranceBps: 1000, InvoiceTotalTolerancePaise: 500}}
	sup2, grn := w.received()
	cmd := w.billCmd(sup2, grn, 10, 5400)
	cmd.InvoiceTotalPaise = 54000 + 2700 + 400
	out, err := w.billHandler("06").Handle(t.Context(), cmd)
	require.NoError(t, err)
	require.Equal(t, bill.ReviewOK, out.Review, "8% is within a 10% tolerance")
	require.EqualValues(t, 400, w.bills.Bills[out.BillID].RoundOff())
}

func TestPostBillHandler_InterStateIsIGSTAndRateVarianceHolds(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, grn := w.received()
	h := w.billHandler("06") // company in Haryana, supplier in Karnataka: IGST
	// PO rate is 5000; a rate of 5400 is 8% over the 2% tolerance
	cmd := w.billCmd(sup, grn, 10, 5400)
	cmd.InvoiceTotalPaise = 54000 + 2700
	out, err := h.Handle(t.Context(), cmd)
	require.NoError(t, err)
	require.Equal(t, bill.ReviewNeedsReview, out.Review)
	b := w.bills.Bills[out.BillID]
	require.EqualValues(t, 2700, b.Tax().IGST)
	require.Zero(t, b.Tax().CGST)
}

func TestPostBillHandler_Refusals(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, grn := w.received()
	other := w.packingMaker("27")

	_, err := w.billHandler("29").Handle(t.Context(), w.billCmd(other, grn, 1, 0))
	require.ErrorIs(t, err, command.ErrWrongSupplier, "a bill takes only its own supplier's receipts")

	// a company without a GSTIN has no state to choose the tax heads by: the missing_field of purchasing (M5)
	noState := command.NewPostBillHandler(w.uow, w.bills, w.receipts, w.orders, w.suppliers, fakeCompany{}, w.nums, w.limits, clock,
		func() bill.ID { return bill.ID(newID()) })
	_, err = noState.Handle(t.Context(), w.billCmd(sup, grn, 1, 0))
	gap, ok := errors.AsType[*completeness.MissingError](err)
	require.True(t, ok, "%v", err)
	require.Equal(t, completeness.MissingError{Kind: completeness.KindCompany, RecordID: w.tenantID.String(), RecordName: "Medisun Pharma", Field: "gstin", Action: completeness.ActionPurchasing}, *gap)

	bad := w.billCmd(sup, grn, 1, 0)
	bad.Lines[0].GRNLineNo = 7
	_, err = w.billHandler("29").Handle(t.Context(), bad)
	require.ErrorIs(t, err, goodsreceipt.ErrInvalid)

	_, err = w.billHandler("29").Handle(t.Context(), w.billCmd(sup, goodsreceipt.ID(newID()), 1, 0))
	require.ErrorIs(t, err, goodsreceipt.ErrNotFound)
}

func TestAcceptBillVarianceHandler_ReleasesAHeldBill(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, grn := w.received()
	out, err := w.billHandler("29").Handle(t.Context(), w.billCmd(sup, grn, 10, 5400))
	require.NoError(t, err)
	require.Equal(t, bill.ReviewNeedsReview, out.Review)

	h := command.NewAcceptBillVarianceHandler(w.bills, clock)
	// maker-checker (PUR-I4): the member who entered the bill cannot release it
	_, err = h.Handle(t.Context(), command.AcceptBillVarianceCommand{TenantID: w.tenantID, Actor: w.actor, BillID: out.BillID})
	require.ErrorIs(t, err, bill.ErrOwnBill)
	require.Equal(t, bill.ReviewNeedsReview, w.bills.Bills[out.BillID].Review(), "a refused release changes nothing")

	checker := memberid.ID(newID())
	_, err = h.Handle(t.Context(), command.AcceptBillVarianceCommand{TenantID: w.tenantID, Actor: checker, BillID: out.BillID})
	require.NoError(t, err)
	require.Equal(t, bill.ReviewOK, w.bills.Bills[out.BillID].Review())
	require.Equal(t, checker, w.bills.Bills[out.BillID].VarianceAcceptedBy())
	_, err = h.Handle(t.Context(), command.AcceptBillVarianceCommand{TenantID: w.tenantID, Actor: checker, BillID: out.BillID})
	require.ErrorIs(t, err, bill.ErrNothingToAccept)
}

// PUR-I2: the supplier's invoice total settles the payable; more than a rupee off is refused with both numbers.
func TestPostBillHandler_InvoiceTotalWithinARupee(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, grn := w.received()
	cmd := w.billCmd(sup, grn, 7, 0) // 7 x 50.00 = 350.00 + 8.75 + 8.75 = 367.50
	cmd.InvoiceTotalPaise = 36800    // printed with a 50-paise round-off
	out, err := w.billHandler("29").Handle(t.Context(), cmd)
	require.NoError(t, err)
	b := w.bills.Bills[out.BillID]
	require.EqualValues(t, 50, b.RoundOff())
	require.EqualValues(t, 36800, b.Outstanding())

	off := w.billCmd(sup, grn, 7, 0)
	off.InvoiceNo = "INV/0099"
	off.InvoiceTotalPaise = 36950
	_, err = w.billHandler("29").Handle(t.Context(), off)
	var mm *bill.TotalMismatchError
	require.ErrorAs(t, err, &mm)
	require.EqualValues(t, 36950, mm.InvoiceTotalPaise)
	require.EqualValues(t, 36750, mm.ComputedTotalPaise)
}

// PUR-I1: a supplier without a GSTIN charges no GST: no tax heads, no input credit.
func TestPostBillHandler_UnregisteredSupplierCarriesNoTax(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := w.packingMaker("29")
	carton := w.carton(0)
	grn, err := w.grnHandler().Handle(t.Context(), command.PostGoodsReceiptCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(),
		SupplierRef: "CH/118", ReceivedOn: fixedNow, Lines: []command.ReceiptLine{
			{Kind: goodsreceipt.LineMaterial, ItemID: carton.String(), RatePaise: 1000, ReceivedQty: 1000}}})
	require.NoError(t, err)
	out, err := w.billHandler("29").Handle(t.Context(), command.PostBillCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(),
		InvoiceNo: "PK-1", BillDate: time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC), ITCEligible: true, InvoiceTotalPaise: 1_000_000,
		Lines: []command.BillLine{{GRNID: grn.ReceiptID.String(), GRNLineNo: 1, Qty: 1000}}})
	require.NoError(t, err)
	b := w.bills.Bills[out.BillID]
	require.Zero(t, b.Tax().Total(), "no GST on an unregistered supplier's bill")
	require.False(t, b.ITCEligible())
	require.EqualValues(t, 1_000_000, b.Outstanding())
}

// PUR-I4 / PUR-M15: a bill against a receipt without an order is compared with the receipt's rate, and an
// explicit 0 bills a line free (it no longer means "take the receipt's rate").
func TestPostBillHandler_POlessReceiptComparedWithItsRate(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup := w.manufacturer(gstinKA)
	grn, err := w.grnHandler().Handle(t.Context(), command.PostGoodsReceiptCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: sup.String(),
		SupplierRef: "INV-7", ReceivedOn: fixedNow, Lines: []command.ReceiptLine{
			{Kind: goodsreceipt.LineProduct, ItemID: w.productID, BatchNumber: "LOT-9", MfgDate: mfgDate, ExpiryDate: expiryDate, MRPPaise: 9000, RatePaise: 4000, ReceivedQty: 20}}})
	require.NoError(t, err)
	w.confirm(grn.ReceiptID)
	cmd := w.billCmd(sup, grn.ReceiptID, 5, 4400) // 10% over the receipt's 4000
	out, err := w.billHandler("29").Handle(t.Context(), cmd)
	require.NoError(t, err)
	require.Equal(t, bill.ReviewNeedsReview, out.Review)

	free := int64(0)
	cmd = w.billCmd(sup, grn.ReceiptID, 5, 0)
	cmd.InvoiceNo = "INV/0050"
	cmd.Lines[0].RatePaise = &free
	cmd.InvoiceTotalPaise = 0
	out, err = w.billHandler("29").Handle(t.Context(), cmd)
	require.NoError(t, err)
	require.Zero(t, w.bills.Bills[out.BillID].Taxable(), "an explicit 0 is a free line")
	require.Equal(t, bill.ReviewNeedsReview, out.Review, "billed free against a rate of 4000 is a variance too")
}

// A new batch carries the maker printed on it (controller ruling 3, option c): a manufacturer's receipt
// stamps the manufacturer itself; a trader's stamps the maker the line names (Inventory falls back to
// the product's manufacturer for an empty name).
func TestPostGoodsReceiptHandler_StampsTheBatchMaker(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	maker := w.manufacturer(gstinKA)
	trader := w.importedTrader("MH-W-20B-54321")
	line := func(name, licence string) command.ReceiptLine {
		l := w.medicineLine(0, 10, 0, 0)
		l.RatePaise, l.ManufacturerName, l.ManufacturingLicenceNumber = 4000, name, licence
		return l
	}
	for i, tc := range []struct {
		name         string
		sup          supplier.ID
		line         command.ReceiptLine
		stampName    string
		stampLicence string
	}{
		{"a manufacturer stamps itself, whatever the line says", maker, line("Other Labs", "MFG/XX/1"), "Sun Remedies", "MFG/KA/123"},
		{"a trader stamps the line's maker", trader, line("Cipla Ltd", "MFG/GJ/777"), "Cipla Ltd", "MFG/GJ/777"},
		{"a trader's line without a maker leaves it to Inventory", trader, line("", ""), "", ""},
	} {
		_, err := w.grnHandler().Handle(t.Context(), command.PostGoodsReceiptCommand{TenantID: w.tenantID, Actor: w.actor, SupplierID: tc.sup.String(),
			SupplierRef: fmt.Sprintf("INV-%d", i), ReceivedOn: fixedNow, Lines: []command.ReceiptLine{tc.line}})
		require.NoError(t, err, tc.name)
		asked := w.judge.asked[len(w.judge.asked)-1]
		got := asked[len(asked)-1]
		require.Equal(t, tc.stampName, got.ManufacturerName, tc.name)
		require.Equal(t, tc.stampLicence, got.ManufacturingLicenceNumber, tc.name)
	}
}

// A trader's new batch whose maker Inventory refuses (unknown, over its limit) answers on the line that
// names it: lines[i].<field> with Inventory's code.
func TestPostGoodsReceiptHandler_ANewBatchWithoutItsMakerIsRefusedOnItsLine(t *testing.T) {
	t.Parallel()
	for _, refusal := range []struct{ Field, Code string }{
		{Field: "manufacturing_licence_number", Code: "required"},
		{Field: "manufacturer_name", Code: "too_long"},
	} {
		w := newWorld(t)
		carton := w.carton(0)
		med := w.medicineLine(0, 10, 0, 0)
		med.RatePaise = 4000
		w.judge.refuse = map[int]command.LineVerdict{2: {Code: string(goodsreceipt.FailureInvalidBatch), Field: refusal.Field, FieldCode: refusal.Code}}
		_, err := w.grnHandler().Handle(t.Context(), command.PostGoodsReceiptCommand{TenantID: w.tenantID, Actor: w.actor,
			SupplierID: w.importedTrader("MH-W-20B-54321").String(), SupplierRef: "INV-1", ReceivedOn: fixedNow, Lines: []command.ReceiptLine{
				{Kind: goodsreceipt.LineMaterial, ItemID: carton.String(), ReceivedQty: 5, RatePaise: 200},
				med,
			}})
		lineErr, ok := errors.AsType[*command.LineError](err)
		require.True(t, ok, "got %v", err)
		require.Equal(t, command.LineError{Index: 1, Field: refusal.Field, Code: refusal.Code}, *lineErr)
		require.Empty(t, w.receipts.Receipts, "nothing is written")
	}
}
