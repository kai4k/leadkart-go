package command

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/docnumber"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/purchaseorder"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// BillLine is one received line a bill takes. Qty is at most what was received and not yet billed; a
// nil rate takes the rate the receipt carries (0 is a line billed free). The discounts are applied to
// Qty x rate in the order trade, scheme, cash.
type BillLine struct {
	GRNID               string
	GRNLineNo           int
	Qty                 int64
	RatePaise           *int64
	TradeDiscountBps    int
	SchemeDiscountPaise int64
	CashDiscountBps     int
}

// PostBillCommand is the input of POST /purchase/bills.
type PostBillCommand struct {
	TenantID    tenancy.ID
	Actor       memberid.ID
	SupplierID  string
	InvoiceNo   string
	BillDate    time.Time
	ITCEligible bool
	// InvoiceTotalPaise is the total printed on the supplier's invoice.
	InvoiceTotalPaise int64
	Lines             []BillLine
	// Charges and TCSPaise are the invoice header's freight-like charges and tax collected at source.
	Charges  []bill.ChargeInput
	TCSPaise int64
}

// PostBillResult carries the bill's id, its number and whether it is held for a rate variance.
type PostBillResult struct {
	BillID bill.ID
	Number string
	Review bill.Review
}

// PostBillHandler enters a supplier's bill: ONE tenant transaction under the supplier's money lock, receipts
// locked in id order (the three-way match: a bill takes at most what was received, is still held and is not yet billed), the GST split by head,
// the due date from the supplier's terms, and the duplicate guard on (supplier, invoice, fiscal year).
type PostBillHandler struct {
	uow       pg.TenantUnitOfWork
	money     MoneyLocker
	bills     bill.Repository
	notes     debitnote.Repository
	openings  openingpayable.Repository
	receipts  goodsreceipt.Repository
	orders    purchaseorder.Repository
	suppliers supplier.Repository
	company   CompanyStateResolver
	numbers   docnumber.Allocator
	limits    TolerancesReader
	now       func() time.Time
	newID     func() bill.ID
}

// NewPostBillHandler wires the handler; the tolerances (rate variance, invoice total) and newID are
// required, now is required.
func NewPostBillHandler(uow pg.TenantUnitOfWork, money MoneyLocker, bills bill.Repository, openings openingpayable.Repository, notes debitnote.Repository, receipts goodsreceipt.Repository, orders purchaseorder.Repository, suppliers supplier.Repository, company CompanyStateResolver, numbers docnumber.Allocator, limits TolerancesReader, now func() time.Time, newID func() bill.ID) PostBillHandler {
	if newID == nil || limits == nil || openings == nil {
		panic("command: NewPostBillHandler tolerances, openings and newID required")
	}
	if now == nil {
		panic("purchase: now is required")
	}
	return PostBillHandler{uow: uow, money: money, bills: bills, openings: openings, notes: notes, receipts: receipts, orders: orders, suppliers: suppliers, company: company, numbers: numbers, limits: limits, now: now, newID: newID}
}

// Handle posts the bill. Refusals: supplier.ErrNotFound / ErrSupplierInactive, a company without a GSTIN (*completeness.MissingError),
// goodsreceipt.ErrNotFound, ErrWrongSupplier, ErrReceiptNotReceived, goodsreceipt.ErrOverBilled, bill.ErrInvalid, bill.ErrDuplicate.
func (h PostBillHandler) Handle(ctx context.Context, cmd PostBillCommand) (PostBillResult, error) {
	if err := requireTenant("post bill", cmd.TenantID); err != nil {
		return PostBillResult{}, err
	}
	// refused before any receipt is locked
	if err := bill.CheckCounts(len(cmd.Lines), len(cmd.Charges)); err != nil {
		return PostBillResult{}, err
	}
	// The company's state is read BEFORE the transaction opens: it comes from Identity on a connection
	// of its own, and taking a second connection inside the bill's transaction is the pool-deadlock shape.
	companyState, err := companyStateOf(ctx, h.company, cmd.TenantID)
	if err != nil {
		return PostBillResult{}, err
	}
	var out PostBillResult
	err = h.uow.WithinTenantTx(ctx, tenancy.ID(cmd.TenantID), func(ctx context.Context) error {
		// a goods return counts what is billed: the two never run together
		if err := h.money.LockMoney(ctx, cmd.TenantID, cmd.SupplierID); err != nil {
			return err
		}
		sup, err := requireActiveSupplier(ctx, h.suppliers, cmd.TenantID, cmd.SupplierID)
		if err != nil {
			return err
		}
		// the bill takes its tax heads from the supplier's state: an imported supplier without one is the gap
		if err := sup.RequireStateToPurchase(); err != nil {
			return err
		}
		// the duplicate guard answers before any receipt is locked: the same invoice sent again must
		// say "already entered", not "already billed" (the insert's unique key stays the final guard)
		if key := bill.InvoiceKey(cmd.InvoiceNo); key != "" {
			entered, err := h.invoiceEntered(ctx, cmd.TenantID, cmd.SupplierID, key, bill.FiscalYear(cmd.BillDate))
			if err != nil {
				return fmt.Errorf("post bill: %w", err)
			}
			if entered {
				return bill.ErrDuplicate
			}
		}
		lines, err := h.takeFromReceipts(ctx, cmd)
		if err != nil {
			return err
		}
		seq, err := h.numbers.Allocate(ctx, cmd.TenantID, cmd.Actor, docnumber.KindBill)
		if err != nil {
			return fmt.Errorf("post bill: %w", err)
		}
		limits, err := h.limits.PurchaseTolerances(ctx, cmd.TenantID)
		if err != nil {
			return fmt.Errorf("post bill: tolerances: %w", err)
		}
		d := sup.Details()
		b, err := bill.New(bill.NewInput{ID: h.newID(), TenantID: cmd.TenantID, NumberSeq: seq, Actor: cmd.Actor, SupplierID: cmd.SupplierID,
			InvoiceNo: cmd.InvoiceNo, BillDate: cmd.BillDate, ITCEligible: cmd.ITCEligible, InvoiceTotalPaise: cmd.InvoiceTotalPaise,
			Lines: lines, Charges: cmd.Charges, TCSPaise: cmd.TCSPaise, Supplier: supplierParty(d), Now: h.now(), Terms: billTerms(d, companyState, limits)})
		if err != nil {
			return err
		}
		if err := h.bills.Add(ctx, b); err != nil {
			return err
		}
		out = PostBillResult{BillID: b.ID(), Number: docnumber.Format(docnumber.KindBill, seq), Review: b.Review()}
		return nil
	})
	return out, err
}

// billTerms are the terms a bill is computed under. A supplier without a GSTIN charges no GST: its bill
// carries no tax heads and no input credit (reverse charge is out of scope).
func billTerms(d supplier.Details, companyState string, limits Tolerances) bill.Terms {
	return bill.Terms{SupplierState: d.StateCode, CompanyState: companyState, SupplierRegistered: d.GSTIN != "",
		TaxOf: billTax(d.StateCode, companyState), PaymentTermsDays: d.PaymentTermsDays, MSMECapped: d.MSMECategory.DueDateCapped(),
		RateToleranceBps: limits.RateToleranceBps, InvoiceTotalTolerancePaise: limits.InvoiceTotalTolerancePaise}
}

// checkBillable refuses a receipt the supplier's bill cannot take.
func checkBillable(g *goodsreceipt.GoodsReceipt, supplierID string) error {
	if g.SupplierID() != supplierID {
		return ErrWrongSupplier
	}
	if g.Status() != goodsreceipt.StatusReceived {
		return fmt.Errorf("%w: receipt is %s", ErrReceiptNotReceived, g.Status())
	}
	return nil
}

// checkStillHeld refuses to bill units the live debit notes already sent back unbilled; free units absorb a
// return first.
// shortcut: units returned at no value after a full rate difference count as unbilled too, so such a line may
// be refused early; store the billed line on a note's line if that happens.
func checkStillHeld(l goodsreceipt.Line, asked int64, returned debitnote.Units) error {
	held := l.ReceivedQty + l.FreeQty - returned.All
	if returned.All > 0 && l.BilledQty-returned.Paid+asked > held {
		return fmt.Errorf("%w: line %d: %d of the units that came in were sent back", goodsreceipt.ErrOverBilled, l.LineNo, returned.All)
	}
	return nil
}

// stampBillLine is the bill's line stamped from the receipt line it takes, and that receipt line. The
// reference rate is the receipt's own rate; posting replaces it with the order's for a line received
// against one.
func stampBillLine(grnID string, gl []goodsreceipt.Line, w BillLine) (bill.LineInput, goodsreceipt.Line, error) {
	if w.GRNLineNo < 1 || w.GRNLineNo > len(gl) {
		return bill.LineInput{}, goodsreceipt.Line{}, fmt.Errorf("%w: receipt line %d", goodsreceipt.ErrInvalid, w.GRNLineNo)
	}
	l := gl[w.GRNLineNo-1]
	rate := l.RatePaise
	if w.RatePaise != nil {
		rate = *w.RatePaise
	}
	return bill.LineInput{GRNID: grnID, GRNLineNo: w.GRNLineNo, Kind: string(l.Kind), ItemID: l.ItemID,
		Description: l.Description, HSN: l.HSN, GSTRateBps: l.GSTRateBps, Qty: w.Qty, RatePaise: rate, ReferenceRatePaise: l.RatePaise,
		TradeDiscountBps: w.TradeDiscountBps, SchemeDiscountPaise: w.SchemeDiscountPaise, CashDiscountBps: w.CashDiscountBps}, l, nil
}

// groupByReceipt is the lines of each receipt, and the receipt ids in the order a bill takes them.
func groupByReceipt(lines []BillLine) ([]string, map[string][]BillLine) {
	byReceipt := map[string][]BillLine{}
	for _, l := range lines {
		byReceipt[l.GRNID] = append(byReceipt[l.GRNID], l)
	}
	grnIDs := slices.Collect(maps.Keys(byReceipt))
	slices.Sort(grnIDs)
	return grnIDs, byReceipt
}

// billTax is the bill's tax rule: common/gsttax between the supplier's and the company's state, each
// head on its own.
func billTax(supplierState, companyState string) func(int64, int) (bill.Tax, error) {
	return func(taxablePaise int64, rateBps int) (bill.Tax, error) {
		s, err := gsttax.Compute(supplierState, companyState, taxablePaise, rateBps)
		return bill.Tax{CGST: s.CGST, SGST: s.SGST, IGST: s.IGST}, err
	}
}

// takeFromReceipts locks each receipt the bill covers (in id order), moves its billing progress and
// returns the bill's lines stamped from the receipt lines.
func (h PostBillHandler) takeFromReceipts(ctx context.Context, cmd PostBillCommand) ([]bill.LineInput, error) {
	grnIDs, byReceipt := groupByReceipt(cmd.Lines)
	prior, err := h.notes.ListLiveOfSupplier(ctx, cmd.TenantID, cmd.SupplierID)
	if err != nil {
		return nil, fmt.Errorf("post bill: %w", err)
	}
	returned := debitnote.NewLedger(nil, prior)
	var out []bill.LineInput
	for _, grnID := range grnIDs {
		taken, err := h.takeFromReceipt(ctx, cmd, grnID, byReceipt[grnID], returned)
		if err != nil {
			return nil, err
		}
		out = append(out, taken...)
	}
	return out, nil
}

func (h PostBillHandler) takeFromReceipt(ctx context.Context, cmd PostBillCommand, grnID string, want []BillLine, returned *debitnote.Ledger) ([]bill.LineInput, error) {
	var out []bill.LineInput
	var poID string
	// poRefs remembers which bill lines receive an order line, to read the order's rate afterwards.
	type poRef struct{ idx, poLineNo int }
	var poRefs []poRef
	err := h.receipts.UpdateByID(ctx, cmd.TenantID, goodsreceipt.ID(grnID), func(g *goodsreceipt.GoodsReceipt) (bool, error) {
		if err := checkBillable(g, cmd.SupplierID); err != nil {
			return false, err
		}
		qs := make([]goodsreceipt.BillQty, 0, len(want))
		gl := g.Lines()
		asked := map[int]int64{}
		for _, w := range want {
			line, l, err := stampBillLine(grnID, gl, w)
			if err != nil {
				return false, err
			}
			asked[w.GRNLineNo] += w.Qty
			if err := checkStillHeld(l, asked[w.GRNLineNo], returned.Units(grnID, l.LineNo)); err != nil {
				return false, err
			}
			qs = append(qs, goodsreceipt.BillQty{LineNo: w.GRNLineNo, Qty: w.Qty})
			out = append(out, line)
			if l.POLineNo > 0 {
				poRefs = append(poRefs, poRef{idx: len(out) - 1, poLineNo: l.POLineNo})
			}
		}
		poID = g.PurchaseOrderID()
		if err := g.ApplyBilling(qs, h.now()); err != nil {
			return false, err
		}
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	if poID != "" && len(poRefs) > 0 {
		po, perr := h.orders.GetByID(ctx, cmd.TenantID, purchaseorder.ID(poID))
		if perr != nil {
			return nil, fmt.Errorf("post bill: load order: %w", perr)
		}
		for _, ref := range poRefs {
			if pl, ok := po.Line(ref.poLineNo); ok {
				out[ref.idx].ReferenceRatePaise = pl.RatePaise
			}
		}
	}
	return out, nil
}

// ----- accept a variance -------------------------------------------------------

// AcceptBillVarianceCommand is the input of POST /bills/{id}/variance-acceptances. The right to release
// (purchase.bills.accept_variance) is decided at the route; Actor is who releases (maker-checker).
type AcceptBillVarianceCommand struct {
	TenantID tenancy.ID
	Actor    memberid.ID
	BillID   bill.ID
	// Version is the bill's version as the approver read it.
	Version int64
}

// AcceptBillVarianceResult is empty: the answer is the resource, read by the caller (ADR 0074).
type AcceptBillVarianceResult struct{}

// AcceptBillVarianceHandler releases a bill held for a rate variance.
type AcceptBillVarianceHandler struct {
	bills bill.Repository
	now   func() time.Time
}

// NewAcceptBillVarianceHandler wires the handler; now is required.
func NewAcceptBillVarianceHandler(bills bill.Repository, now func() time.Time) AcceptBillVarianceHandler {
	if now == nil {
		panic("purchase: now is required")
	}
	return AcceptBillVarianceHandler{bills: bills, now: now}
}

// Handle accepts the variance under the bill's row lock. bill.ErrNothingToAccept when the bill is not
// held; bill.ErrOwnBill when the caller entered or edited the bill; bill.ErrStale when it changed since.
func (h AcceptBillVarianceHandler) Handle(ctx context.Context, cmd AcceptBillVarianceCommand) (AcceptBillVarianceResult, error) {
	if err := requireTenant("accept bill variance", cmd.TenantID); err != nil {
		return AcceptBillVarianceResult{}, err
	}
	now := h.now()
	err := h.bills.UpdateByID(ctx, cmd.TenantID, cmd.BillID, func(b *bill.Bill) (bool, error) {
		if b.Version() != cmd.Version {
			return false, bill.ErrStale
		}
		merr := b.AcceptVariance(cmd.Actor, now)
		return merr == nil, merr
	})
	return AcceptBillVarianceResult{}, err
}

// invoiceEntered reports whether the books already hold the supplier's invoice of the fiscal year: as a live
// bill, or as a bill taken over at the cut-over (an opening payable), however its number is written.
func (h PostBillHandler) invoiceEntered(ctx context.Context, tid tenancy.ID, supplierID, key, year string) (bool, error) {
	entered, err := h.bills.ExistsInvoice(ctx, tid, supplierID, key, year)
	if err != nil || entered {
		return entered, err
	}
	taken, err := h.openings.ListBillKeys(ctx, tid, []string{supplierID})
	if err != nil {
		return false, fmt.Errorf("opening payables: %w", err)
	}
	return slices.ContainsFunc(taken, func(k openingpayable.Key) bool {
		return bill.InvoiceKey(k.Number) == key && bill.FiscalYear(k.BillDate) == year
	}), nil
}
