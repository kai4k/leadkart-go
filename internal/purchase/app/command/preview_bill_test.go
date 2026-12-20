package command_test

import (
	"context"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

func (w *world) previewHandler(companyState string) command.PreviewBillHandler {
	return command.NewPreviewBillHandler(w.uow, w.receipts, w.suppliers, fakeCompany{state: companyState}, w.limits)
}

// onlyReceiptReads and onlySupplierReads are the two repositories with their one read each: any other
// method falls to the nil embedded interface and panics. The audit exemption of the route
// (authn.UnauditedReadOnlyRoutes, ADR 0087 amendment) rests on this.
type onlyReceiptReads struct {
	goodsreceipt.Repository
	reads goodsreceipt.Repository
}

func (r onlyReceiptReads) GetByIDs(ctx context.Context, tid tenant.ID, ids []goodsreceipt.ID) ([]*goodsreceipt.GoodsReceipt, error) {
	return r.reads.GetByIDs(ctx, tid, ids)
}

type onlySupplierReads struct {
	supplier.Repository
	reads supplier.Repository
}

func (r onlySupplierReads) GetByID(ctx context.Context, tid tenant.ID, id supplier.ID) (*supplier.Supplier, error) {
	return r.reads.GetByID(ctx, tid, id)
}

// The route is not audited because it only reads: a full draft is totalled over repositories that can
// do nothing else, and the handler holds no outbox, publisher or number sequence.
func TestPreviewBillHandler_UsesOnlyRepositoryReads(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, grn := w.received()
	h := command.NewPreviewBillHandler(w.uow, onlyReceiptReads{reads: w.receipts}, onlySupplierReads{reads: w.suppliers},
		fakeCompany{state: "29"}, w.limits)
	_, err := h.Handle(t.Context(), previewOf(w.billCmd(sup, grn, 7, 0)))
	require.NoError(t, err)
}

func previewOf(c command.PostBillCommand) command.PreviewBillCommand {
	return command.PreviewBillCommand{TenantID: c.TenantID, SupplierID: c.SupplierID, ITCEligible: c.ITCEligible,
		InvoiceTotalPaise: &c.InvoiceTotalPaise, Lines: c.Lines, Charges: c.Charges, TCSPaise: c.TCSPaise}
}

func TestPreviewBillHandler_AnswersWhatPostingStoresAndWritesNothing(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, grn := w.received()
	cmd := w.billCmd(sup, grn, 7, 0)
	slab := 1800
	cmd.Lines[0].TradeDiscountBps, cmd.Lines[0].SchemeDiscountPaise, cmd.Lines[0].CashDiscountBps = 1000, 100, 200
	cmd.Charges = []bill.ChargeInput{{Kind: bill.ChargeFreight, AmountPaise: 1000, GSTRateBps: &slab}, {Kind: bill.ChargeOther, Label: "Loading", AmountPaise: 500}}
	cmd.TCSPaise = 30
	preview, err := w.previewHandler("29").Handle(t.Context(), previewOf(cmd))
	require.NoError(t, err)
	require.Empty(t, w.bills.Bills)
	require.Zero(t, w.receipts.Receipts[grn].Lines()[0].BilledQty, "the receipt is not billed")
	require.Zero(t, w.nums.next["bill"], "no number is taken")

	cmd.InvoiceTotalPaise = preview.Amounts.ComputedTotalPaise + 40
	preview, err = w.previewHandler("29").Handle(t.Context(), previewOf(cmd))
	require.NoError(t, err)
	out, err := w.billHandler("29").Handle(t.Context(), cmd)
	require.NoError(t, err)

	b := w.bills.Bills[out.BillID]
	require.Equal(t, b.Lines(), preview.Amounts.Lines)
	require.Equal(t, b.Charges(), preview.Amounts.Charges)
	require.Equal(t, b.Tax(), preview.Amounts.Tax)
	require.Equal(t, b.Taxable(), preview.Amounts.TaxablePaise)
	require.Equal(t, b.Discount(), preview.Amounts.DiscountPaise)
	require.Equal(t, b.ChargesTaxable(), preview.Amounts.ChargesTaxablePaise)
	require.Equal(t, b.ChargesExempt(), preview.Amounts.ChargesExemptPaise)
	require.Equal(t, b.TCS(), preview.Amounts.TCSPaise)
	require.Equal(t, b.RoundOff(), preview.RoundOffPaise)
	require.Equal(t, b.Total(), preview.TotalPaise)
	require.Equal(t, b.ITCEligible(), preview.ITCEligible)
	require.Equal(t, b.SupplierState(), preview.SupplierState)
	require.Equal(t, b.CompanyState(), preview.CompanyState)
	require.NotNil(t, preview.WithinTolerance)
	require.True(t, *preview.WithinTolerance)
}

func TestPreviewBillHandler_AHalfFilledDraftTotalsTheCompleteLines(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, grn := w.received()
	h := w.previewHandler("29")
	full := w.billCmd(sup, grn, 7, 0)
	cmd := previewOf(full)
	cmd.InvoiceTotalPaise = nil
	cmd.Lines = append(cmd.Lines, command.BillLine{}, command.BillLine{GRNID: grn.String(), GRNLineNo: 1})
	cmd.Charges = []bill.ChargeInput{{}, {Kind: bill.ChargeFreight}, {Kind: bill.ChargeOther, AmountPaise: 500}}

	out, err := h.Handle(t.Context(), cmd)
	require.NoError(t, err)
	require.Len(t, out.Amounts.Lines, 1)
	require.Empty(t, out.Amounts.Charges)
	require.EqualValues(t, 36750, out.TotalPaise)
	require.Zero(t, out.RoundOffPaise)
	require.Nil(t, out.WithinTolerance)

	// an invoice total out of tolerance is reported, never refused
	far := int64(36950)
	cmd.InvoiceTotalPaise = &far
	out, err = h.Handle(t.Context(), cmd)
	require.NoError(t, err)
	require.False(t, *out.WithinTolerance)
	require.EqualValues(t, 36750, out.TotalPaise)
	require.Zero(t, out.RoundOffPaise)
	require.EqualValues(t, 100, out.TolerancePaise)

	// no complete line yet: nothing to total, and the TCS typed ahead of the lines is not judged
	cmd.Lines, cmd.TCSPaise, cmd.InvoiceTotalPaise = nil, 30, nil
	out, err = h.Handle(t.Context(), cmd)
	require.NoError(t, err)
	require.Zero(t, out.TotalPaise)
	require.Empty(t, out.Amounts.Lines)
}

func TestPreviewBillHandler_RefusesWhatPostingRefuses(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, grn := w.received()
	base := previewOf(w.billCmd(sup, grn, 7, 0))

	wrong := base
	wrong.SupplierID = w.packingMaker("29").String()
	_, err := w.previewHandler("29").Handle(t.Context(), wrong)
	require.ErrorIs(t, err, command.ErrWrongSupplier)

	badLine := base
	badLine.Lines = []command.BillLine{{GRNID: grn.String(), GRNLineNo: 9, Qty: 1}}
	_, err = w.previewHandler("29").Handle(t.Context(), badLine)
	require.ErrorIs(t, err, goodsreceipt.ErrInvalid)

	discount := base
	discount.Lines = []command.BillLine{{GRNID: grn.String(), GRNLineNo: 1, Qty: 1, SchemeDiscountPaise: 1_000_000}}
	_, err = w.previewHandler("29").Handle(t.Context(), discount)
	require.ErrorIs(t, err, bill.ErrInvalid)

	tcs := base
	tcs.TCSPaise = 100_000
	_, err = w.previewHandler("29").Handle(t.Context(), tcs)
	require.ErrorIs(t, err, bill.ErrTCSTooHigh)
}

// An oversized draft is refused on its counts, before any receipt is read or locked: the receipt it names
// does not exist, so reaching the receipts would answer "not found".
func TestBillHandlers_RefuseTooManyLinesOrChargesBeforeTheReceipts(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, grn := w.received()
	cmd := w.billCmd(sup, grn, 1, 0)
	line := cmd.Lines[0]
	line.GRNID = "00000000-0000-7000-8000-000000000000"

	lines := cmd
	lines.Lines = slices.Repeat([]command.BillLine{line}, bill.MaxLines+1)
	charges := cmd
	charges.Lines = []command.BillLine{line}
	charges.Charges = slices.Repeat([]bill.ChargeInput{{Kind: bill.ChargePacking, AmountPaise: 1}}, bill.MaxCharges+1)

	for name, c := range map[string]command.PostBillCommand{"lines": lines, "charges": charges} {
		_, err := w.previewHandler("29").Handle(t.Context(), previewOf(c))
		require.ErrorIs(t, err, bill.ErrInvalid, "preview, too many %s", name)
		_, err = w.billHandler("29").Handle(t.Context(), c)
		require.ErrorIs(t, err, bill.ErrInvalid, "create, too many %s", name)
	}
}

func TestPreviewBillHandler_RefusesANegativeInvoiceTotal(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, grn := w.received()
	cmd := previewOf(w.billCmd(sup, grn, 1, 0))
	negative := int64(-50)
	cmd.Lines, cmd.InvoiceTotalPaise = nil, &negative

	_, err := w.previewHandler("29").Handle(t.Context(), cmd)
	require.ErrorIs(t, err, bill.ErrInvalid)
	require.ErrorContains(t, err, "invoice_total_paise")
}
