package command

import (
	"context"
	"fmt"
	"slices"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
)

// ReviseBillCommand enters a held bill again. SupplierID is ignored: a bill never changes supplier.
type ReviseBillCommand struct {
	PostBillCommand
	BillID bill.ID
	// Version is the bill's version as the editor read it.
	Version int64
}

// ReviseBillResult is empty: the answer is the resource, read by the caller (ADR 0074).
type ReviseBillResult struct{}

// ReviseBillHandler rewrites the header and prices of a held bill. Its receipt lines and quantities stay,
// so no receipt changes.
type ReviseBillHandler struct {
	post PostBillHandler
}

// NewReviseBillHandler wires the handler over what posting a bill needs.
func NewReviseBillHandler(post PostBillHandler) ReviseBillHandler {
	return ReviseBillHandler{post: post}
}

// Handle revises the bill. Refusals: bill.ErrNotHeld, ErrStale, ErrCancelled, ErrHasSettlements, ErrDuplicate,
// ErrInvalid, and the total mismatch of posting.
func (h ReviseBillHandler) Handle(ctx context.Context, cmd ReviseBillCommand) (ReviseBillResult, error) {
	if err := requireTenant("revise bill", cmd.TenantID); err != nil {
		return ReviseBillResult{}, err
	}
	if err := bill.CheckCounts(len(cmd.Lines), len(cmd.Charges)); err != nil {
		return ReviseBillResult{}, err
	}
	if slices.ContainsFunc(cmd.Lines, func(l BillLine) bool { return l.RatePaise == nil }) {
		return ReviseBillResult{}, fmt.Errorf("%w: an edit states every line's rate", bill.ErrInvalid)
	}
	companyState, err := companyStateOf(ctx, h.post.company, cmd.TenantID)
	if err != nil {
		return ReviseBillResult{}, err
	}
	// whose money lock to take, read before the transaction: a bill never changes supplier
	b, err := h.post.bills.GetByID(ctx, cmd.TenantID, cmd.BillID)
	if err != nil {
		return ReviseBillResult{}, err
	}
	err = h.post.uow.WithinTenantTx(ctx, tenancy.ID(cmd.TenantID), func(ctx context.Context) error {
		return h.revise(ctx, cmd, b, companyState)
	})
	if err != nil {
		return ReviseBillResult{}, fmt.Errorf("revise bill: %w", err)
	}
	return ReviseBillResult{}, nil
}

func (h ReviseBillHandler) revise(ctx context.Context, cmd ReviseBillCommand, b *bill.Bill, companyState string) error {
	p := h.post
	if err := p.money.LockMoney(ctx, cmd.TenantID, b.SupplierID()); err != nil {
		return err
	}
	if err := refuseDebited(ctx, p.bills, p.notes, cmd.TenantID, b); err != nil {
		return err
	}
	sup, err := requireActiveSupplier(ctx, p.suppliers, cmd.TenantID, b.SupplierID())
	if err != nil {
		return err
	}
	if err := sup.RequireStateToPurchase(); err != nil {
		return err
	}
	if key, year := bill.InvoiceKey(cmd.InvoiceNo), bill.FiscalYear(cmd.BillDate); key != "" && (key != b.InvoiceKey() || year != b.FiscalYear()) {
		entered, err := p.bills.ExistsInvoice(ctx, cmd.TenantID, b.SupplierID(), key, year)
		if err != nil {
			return err
		}
		if entered {
			return bill.ErrDuplicate
		}
	}
	limits, err := p.limits.PurchaseTolerances(ctx, cmd.TenantID)
	if err != nil {
		return fmt.Errorf("tolerances: %w", err)
	}
	d := sup.Details()
	return p.bills.UpdateByID(ctx, cmd.TenantID, cmd.BillID, func(b *bill.Bill) (bool, error) {
		if b.Version() != cmd.Version {
			return false, bill.ErrStale
		}
		err := b.Revise(bill.NewInput{Actor: cmd.Actor, InvoiceNo: cmd.InvoiceNo, BillDate: cmd.BillDate, ITCEligible: cmd.ITCEligible,
			InvoiceTotalPaise: cmd.InvoiceTotalPaise, Lines: repriced(b.Lines(), cmd.Lines), Charges: cmd.Charges, TCSPaise: cmd.TCSPaise,
			Supplier: supplierParty(d), Now: p.now(), Terms: billTerms(d, companyState, limits)})
		return err == nil, err
	})
}

// repriced is the wanted prices on the bill's own lines, position by position; [bill.Bill.Revise] refuses
// wanted lines that are not the bill's.
func repriced(have []bill.Line, want []BillLine) []bill.LineInput {
	out := make([]bill.LineInput, len(want))
	for i, w := range want {
		var l bill.Line
		if i < len(have) {
			l = have[i]
		}
		out[i] = bill.LineInput{GRNID: w.GRNID, GRNLineNo: w.GRNLineNo, Kind: l.Kind, ItemID: l.ItemID,
			Description: l.Description, HSN: l.HSN, GSTRateBps: l.GSTRateBps, Qty: w.Qty, RatePaise: *w.RatePaise,
			ReferenceRatePaise: l.ReferenceRatePaise, TradeDiscountBps: w.TradeDiscountBps,
			SchemeDiscountPaise: w.SchemeDiscountPaise, CashDiscountBps: w.CashDiscountBps}
	}
	return out
}
