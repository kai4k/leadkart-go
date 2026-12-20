package command

import (
	"context"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// PreviewBillCommand is the input of POST /purchase/bill-previews: the money part of an unsaved bill. It
// may be half filled; a line or charge not yet complete is left out. It changes nothing.
type PreviewBillCommand struct {
	TenantID    tenant.ID
	SupplierID  string
	ITCEligible bool
	// InvoiceTotalPaise is nil until the supplier's total is typed.
	InvoiceTotalPaise *int64
	Lines             []BillLine
	Charges           []bill.ChargeInput
	TCSPaise          int64
}

// PreviewBillResult is what posting the draft would store.
type PreviewBillResult struct {
	ITCEligible   bool
	SupplierState string
	CompanyState  string
	Amounts       bill.Amounts
	// TotalPaise is the invoice total when one is given within tolerance (RoundOffPaise takes the computed
	// total to it), else the computed total.
	TotalPaise     int64
	RoundOffPaise  int64
	TolerancePaise int64
	// WithinTolerance is nil without an invoice total; false is a bill that posting would refuse.
	WithinTolerance *bool
}

// PreviewBillHandler computes an unsaved bill with the arithmetic of [PostBillHandler]. It reads only: no
// lock, no billing progress, no number, no event. It does not judge over-billing or a duplicate invoice.
type PreviewBillHandler struct {
	uow       pg.TenantUnitOfWork
	receipts  goodsreceipt.Repository
	suppliers supplier.Repository
	company   CompanyStateResolver
	limits    TolerancesReader
}

// NewPreviewBillHandler wires the handler.
func NewPreviewBillHandler(uow pg.TenantUnitOfWork, receipts goodsreceipt.Repository, suppliers supplier.Repository, company CompanyStateResolver, limits TolerancesReader) PreviewBillHandler {
	if limits == nil {
		panic("command: NewPreviewBillHandler tolerances required")
	}
	return PreviewBillHandler{uow: uow, receipts: receipts, suppliers: suppliers, company: company, limits: limits}
}

// Handle computes the draft, refusing what posting it would refuse of the same values.
func (h PreviewBillHandler) Handle(ctx context.Context, cmd PreviewBillCommand) (PreviewBillResult, error) {
	if err := requireTenant("preview bill", cmd.TenantID); err != nil {
		return PreviewBillResult{}, err
	}
	if cmd.InvoiceTotalPaise != nil {
		if err := bill.CheckInvoiceTotal(*cmd.InvoiceTotalPaise); err != nil {
			return PreviewBillResult{}, err
		}
	}
	// only complete rows count; refused before any receipt is read
	complete, charges := completeLines(cmd.Lines), completeCharges(cmd.Charges)
	if err := bill.CheckCounts(len(complete), len(charges)); err != nil {
		return PreviewBillResult{}, err
	}
	companyState, err := companyStateOf(ctx, h.company, cmd.TenantID)
	if err != nil {
		return PreviewBillResult{}, err
	}
	var out PreviewBillResult
	err = h.uow.WithinTenantTx(ctx, cmd.TenantID.String(), func(ctx context.Context) error {
		sup, err := requireActiveSupplier(ctx, h.suppliers, cmd.TenantID, cmd.SupplierID)
		if err != nil {
			return err
		}
		if err := sup.RequireStateToPurchase(); err != nil {
			return err
		}
		lines, err := h.readReceipts(ctx, cmd, complete)
		if err != nil {
			return err
		}
		limits, err := h.limits.PurchaseTolerances(ctx, cmd.TenantID)
		if err != nil {
			return err
		}
		terms := billTerms(sup.Details(), companyState, limits)
		// TCS typed ahead of the first line has nothing to be a percentage of
		tcs := cmd.TCSPaise
		if len(lines) == 0 {
			tcs = 0
		}
		a, err := bill.Calculate(lines, charges, tcs, terms)
		if err != nil {
			return err
		}
		out = PreviewBillResult{ITCEligible: cmd.ITCEligible && terms.SupplierRegistered, SupplierState: terms.SupplierState,
			CompanyState: terms.CompanyState, Amounts: a, TotalPaise: a.ComputedTotalPaise, TolerancePaise: terms.InvoiceTotalTolerancePaise}
		if cmd.InvoiceTotalPaise != nil {
			roundOff, within := a.RoundOff(*cmd.InvoiceTotalPaise, terms.InvoiceTotalTolerancePaise)
			out.WithinTolerance = &within
			if within {
				out.RoundOffPaise, out.TotalPaise = roundOff, *cmd.InvoiceTotalPaise
			}
		}
		return nil
	})
	return out, err
}

// readReceipts stamps the complete lines from their receipts, in the order posting takes them.
func (h PreviewBillHandler) readReceipts(ctx context.Context, cmd PreviewBillCommand, complete []BillLine) ([]bill.LineInput, error) {
	grnIDs, byReceipt := groupByReceipt(complete)
	ids := make([]goodsreceipt.ID, len(grnIDs))
	for i, id := range grnIDs {
		ids[i] = goodsreceipt.ID(id)
	}
	found, err := h.receipts.GetByIDs(ctx, cmd.TenantID, ids)
	if err != nil {
		return nil, err
	}
	receipts := make(map[string]*goodsreceipt.GoodsReceipt, len(found))
	for _, g := range found {
		receipts[g.ID().String()] = g
	}
	var out []bill.LineInput
	for _, grnID := range grnIDs {
		g, ok := receipts[grnID]
		if !ok {
			return nil, goodsreceipt.ErrNotFound
		}
		if err := checkBillable(g, cmd.SupplierID); err != nil {
			return nil, err
		}
		gl := g.Lines()
		for _, w := range byReceipt[grnID] {
			line, _, err := stampBillLine(grnID, gl, w)
			if err != nil {
				return nil, err
			}
			out = append(out, line)
		}
	}
	return out, nil
}

// completeLines leaves out a line with no receipt line or quantity picked yet.
func completeLines(in []BillLine) []BillLine {
	out := make([]BillLine, 0, len(in))
	for _, l := range in {
		if l.GRNID != "" && l.GRNLineNo > 0 && l.Qty > 0 {
			out = append(out, l)
		}
	}
	return out
}

// completeCharges leaves out a charge still being typed: no kind, no amount, or "other" without its label.
func completeCharges(in []bill.ChargeInput) []bill.ChargeInput {
	var out []bill.ChargeInput
	for _, c := range in {
		if c.Kind == "" || c.AmountPaise == 0 || (c.Kind == bill.ChargeOther && strings.TrimSpace(c.Label) == "") {
			continue
		}
		out = append(out, c)
	}
	return out
}
