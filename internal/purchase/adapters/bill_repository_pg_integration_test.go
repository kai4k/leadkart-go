//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.

package adapters_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// The same supplier invoice entered twice in a fiscal year is bill.ErrDuplicate: the repository names the
// unique key the insert breaks (migration 20261214400002 reordered it, invoice before supplier). The same
// invoice number from another supplier is another bill.
// SQL-contract: the unique key uq_purchase_bills_tenant_invoice_supplier raises the 23505 the repository maps to bill.ErrDuplicate.
func TestBillRepository_TheSameSupplierInvoiceTwiceIsADuplicate(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	repo := adapters.NewBillRepository(purchasePool(t), b.tx)
	billDate := time.Date(2026, 5, 20, 0, 0, 0, 0, time.UTC)
	enter := func(seq int64, sup supplier.ID) error {
		t.Helper()
		grn, err := goodsreceipt.New(goodsreceipt.NewInput{ID: goodsreceipt.ID(ids.NewV7().String()), TenantID: b.tid, NumberSeq: seq, Actor: b.actor,
			SupplierID: sup.String(), SupplierRef: "DC-1", ReceivedOn: billDate, Now: time.Now().UTC(),
			Lines: []goodsreceipt.LineInput{{Kind: goodsreceipt.LineMaterial, ItemID: ids.NewV7().String(), RatePaise: 100, ReceivedQty: 100}}})
		require.NoError(t, err)
		require.NoError(t, adapters.NewGoodsReceiptRepository(purchasePool(t), b.tx).Add(t.Context(), grn))
		bl, err := bill.New(bill.NewInput{ID: bill.ID(ids.NewV7().String()), TenantID: b.tid, NumberSeq: seq, Actor: b.actor,
			SupplierID: sup.String(), InvoiceNo: "INV/0042", BillDate: billDate, InvoiceTotalPaise: 10_000,
			Terms: bill.Terms{SupplierState: "29", CompanyState: "29", PaymentTermsDays: 30, InvoiceTotalTolerancePaise: 100},
			Lines: []bill.LineInput{{GRNID: grn.ID().String(), GRNLineNo: 1, Kind: "material", ItemID: ids.NewV7().String(), Qty: 100, RatePaise: 100, ReferenceRatePaise: 100}},
			Now:   time.Now().UTC()})
		require.NoError(t, err)
		return repo.Add(t.Context(), bl)
	}
	require.NoError(t, enter(1, b.supplier))
	require.ErrorIs(t, enter(2, b.supplier), bill.ErrDuplicate)
	require.NoError(t, enter(3, b.newSupplier()), "another supplier's invoice of the same number is its own bill")
}

// The invoice number is taken by the supplier's live bills only: once a bill is cancelled it can be entered again.
//
// SQL-contract: the live-only partial unique index uq_purchase_bills_live_invoice.
func TestBillRepository_SameInvoiceAfterCancelIsAccepted(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	repo := adapters.NewBillRepository(purchasePool(t), b.tx)
	first := b.billOwing(1, 8_000)
	taken, err := repo.GetByID(t.Context(), b.tid, first)
	require.NoError(t, err)
	again := func(seq int64) error {
		t.Helper()
		line := taken.Lines()[0]
		bl, err := bill.New(bill.NewInput{ID: bill.ID(ids.NewV7().String()), TenantID: b.tid, NumberSeq: seq, Actor: b.actor,
			SupplierID: b.supplier.String(), InvoiceNo: taken.InvoiceNo(), BillDate: taken.BillDate(), InvoiceTotalPaise: 8_000,
			Terms: bill.Terms{SupplierState: "29", CompanyState: "29", PaymentTermsDays: 30, InvoiceTotalTolerancePaise: 100},
			Lines: []bill.LineInput{{GRNID: line.GRNID, GRNLineNo: line.GRNLineNo, Kind: line.Kind, ItemID: line.ItemID, Qty: line.Qty,
				RatePaise: line.RatePaise, ReferenceRatePaise: line.RatePaise}},
			Now: time.Now().UTC()})
		require.NoError(t, err)
		return repo.Add(t.Context(), bl)
	}
	require.ErrorIs(t, again(2), bill.ErrDuplicate)
	_, err = command.NewCancelBillHandler(b.tx, adapters.NewSupplierMoneyLock(purchasePool(t)), repo, time.Now).
		Handle(t.Context(), command.CancelBillCommand{TenantID: b.tid, Bill: first, Reason: "entered twice", Actor: b.actor})
	require.NoError(t, err)
	require.NoError(t, again(3))
}
