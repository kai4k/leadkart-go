package command_test

import (
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
)

// A held bill is released or edited only as it was read: a change in between refuses both.
func TestHeldBill_AStaleVersionIsRefused(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, grn := w.received()
	cmd := w.billCmd(sup, grn, 40, 6000)
	out, err := w.billHandler("29").Handle(t.Context(), cmd)
	require.NoError(t, err)
	read := w.bills.Bills[out.BillID].Version()
	revise := command.NewReviseBillHandler(w.billHandler("29"))
	edit := command.ReviseBillCommand{PostBillCommand: cmd, BillID: out.BillID, Version: read}
	_, err = revise.Handle(t.Context(), edit)
	require.NoError(t, err)

	_, err = revise.Handle(t.Context(), edit)
	require.ErrorIs(t, err, bill.ErrStale)
	accept := command.NewAcceptBillVarianceHandler(w.bills, clock)
	release := command.AcceptBillVarianceCommand{TenantID: w.tenantID, Actor: memberid.ID(newID()), BillID: out.BillID, Version: read}
	_, err = accept.Handle(t.Context(), release)
	require.ErrorIs(t, err, bill.ErrStale, "the approver saw the bill as it was before the edit")
	require.Equal(t, bill.ReviewNeedsReview, w.bills.Bills[out.BillID].Review())

	release.Version = w.bills.Bills[out.BillID].Version()
	_, err = accept.Handle(t.Context(), release)
	require.NoError(t, err)
}

// An invoice the books took over at the cut-over is not entered again as a bill, however it is typed.
func TestBill_AnInvoiceTakenAsAnOpeningPayableIsRefused(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sup, grn := w.received()
	w.openingBill(sup, "inv-0042", time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC))

	_, err := w.billHandler("29").Handle(t.Context(), w.billCmd(sup, grn, 40, 0))
	require.ErrorIs(t, err, bill.ErrDuplicate)

	cmd := w.billCmd(sup, grn, 40, 6000)
	cmd.InvoiceNo = "INV/43"
	out, err := w.billHandler("29").Handle(t.Context(), cmd)
	require.NoError(t, err)
	cmd.InvoiceNo = "INV/0042"
	_, err = command.NewReviseBillHandler(w.billHandler("29")).Handle(t.Context(),
		command.ReviseBillCommand{PostBillCommand: cmd, BillID: out.BillID, Version: w.bills.Bills[out.BillID].Version()})
	require.ErrorIs(t, err, bill.ErrDuplicate)
}

func (w *world) openingBill(sup supplier.ID, number string, dated time.Time) openingpayable.ID {
	w.t.Helper()
	o, err := openingpayable.New(openingpayable.NewInput{ID: openingpayable.ID(newID()), TenantID: w.tenantID, SupplierID: sup.String(),
		Kind: openingpayable.KindBill, Number: number, BillDate: dated, TermsDays: 30, OpenPaise: 50000, ImportID: newID(), Actor: w.actor, Now: fixedNow})
	require.NoError(w.t, err)
	require.NoError(w.t, w.openings.AddMany(w.t.Context(), w.tenantID, []*openingpayable.OpeningPayable{o}))
	return o.ID()
}

// billedInvoice puts a live bill of the supplier's invoice into the books.
func (w *world) billedInvoice(sup supplier.ID, invoiceNo string, dated time.Time) {
	w.t.Helper()
	require.NoError(w.t, w.bills.Add(w.t.Context(), bill.UnmarshalFromDB(bill.Snapshot{ID: bill.ID(newID()), TenantID: w.tenantID,
		SupplierID: sup.String(), InvoiceNo: invoiceNo, InvoiceKey: bill.InvoiceKey(invoiceNo), FiscalYear: bill.FiscalYear(dated),
		BillDate: dated, Status: bill.StatusLive})))
}
