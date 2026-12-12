package integrationevents_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/jobwork"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/material"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/purchaseorder"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
	"github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
)

var at = time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

func newID() string { return ids.NewV7().String() }

// Every fact a Purchase aggregate records has its own topic: no topic is shared by two facts.
func TestFromDomainEvent_MapsEveryFactToItsTopic(t *testing.T) {
	t.Parallel()
	tid, sup := tenant.ID(newID()), newID()
	for _, tc := range []struct {
		event any
		want  string
	}{
		{supplier.Registered{SupplierID: supplier.ID(newID()), TenantID: tid, Source: supplier.SourceManual, Kind: supplier.KindPacking, At: at}, "purchase.suppliers_registered.v1"},
		{supplier.Updated{SupplierID: supplier.ID(newID()), TenantID: tid, At: at}, "purchase.supplier_updated.v1"},
		{supplier.Deactivated{SupplierID: supplier.ID(newID()), TenantID: tid, At: at}, "purchase.supplier_deactivated.v1"},
		{supplier.Reactivated{SupplierID: supplier.ID(newID()), TenantID: tid, At: at}, "purchase.supplier_reactivated.v1"},
		{material.Registered{MaterialID: material.ID(newID()), TenantID: tid, At: at}, "purchase.material_registered.v1"},
		{material.Updated{MaterialID: material.ID(newID()), TenantID: tid, At: at}, "purchase.material_updated.v1"},
		{material.Deactivated{MaterialID: material.ID(newID()), TenantID: tid, At: at}, "purchase.material_deactivated.v1"},
		{material.Reactivated{MaterialID: material.ID(newID()), TenantID: tid, At: at}, "purchase.material_reactivated.v1"},
		{material.StockMoved{MaterialID: material.ID(newID()), TenantID: tid, At: at}, "purchase.material_stock_moved.v1"},
		{purchaseorder.Drafted{OrderID: purchaseorder.ID(newID()), TenantID: tid, SupplierID: sup, At: at}, "purchase.po_drafted.v1"},
		{purchaseorder.Edited{OrderID: purchaseorder.ID(newID()), TenantID: tid, SupplierID: sup, At: at}, "purchase.po_edited.v1"},
		{purchaseorder.Placed{OrderID: purchaseorder.ID(newID()), TenantID: tid, SupplierID: sup, At: at}, "purchase.po_placed.v1"},
		{purchaseorder.Received{OrderID: purchaseorder.ID(newID()), TenantID: tid, SupplierID: sup, At: at}, "purchase.po_received.v1"},
		{purchaseorder.ShortClosed{OrderID: purchaseorder.ID(newID()), TenantID: tid, SupplierID: sup, At: at}, "purchase.po_short_closed.v1"},
		{purchaseorder.Cancelled{OrderID: purchaseorder.ID(newID()), TenantID: tid, SupplierID: sup, At: at}, "purchase.po_cancelled.v1"},
		{goodsreceipt.Posted{ReceiptID: goodsreceipt.ID(newID()), TenantID: tid, SupplierID: sup, At: at}, "purchase.goods_received.v1"},
		{goodsreceipt.Billed{ReceiptID: goodsreceipt.ID(newID()), TenantID: tid, SupplierID: sup, At: at}, "purchase.goods_receipt_billed.v1"},
		{bill.Posted{BillID: bill.ID(newID()), TenantID: tid, SupplierID: sup, At: at}, "purchase.bill_posted.v1"},
		{bill.VarianceAccepted{BillID: bill.ID(newID()), TenantID: tid, SupplierID: sup, At: at}, "purchase.bill_variance_accepted.v1"},
		{bill.Paid{BillID: bill.ID(newID()), TenantID: tid, SupplierID: sup, At: at}, "purchase.bill_paid.v1"},
		{bill.Debited{BillID: bill.ID(newID()), TenantID: tid, SupplierID: sup, At: at}, "purchase.bill_debited.v1"},
		{openingpayable.Registered{PayableID: openingpayable.ID(newID()), TenantID: tid, SupplierID: sup, OpenPaise: 5, At: at}, "purchase.opening_payables_posted.v1"},
		{payment.Recorded{PaymentID: payment.ID(newID()), TenantID: tid, SupplierID: sup, AmountPaise: 5, At: at}, "purchase.supplier_paid.v1"},
		{payment.AdvanceApplied{PaymentID: payment.ID(newID()), TenantID: tid, SupplierID: sup, AmountPaise: 5, At: at}, "purchase.advance_applied.v1"},
		{debitnote.Issued{NoteID: debitnote.ID(newID()), TenantID: tid, SupplierID: sup, At: at}, "purchase.debit_note_issued.v1"},
		{debitnote.CreditNoteRecorded{NoteID: debitnote.ID(newID()), TenantID: tid, SupplierID: sup, At: at}, "purchase.credit_note_recorded.v1"},
		{jobwork.Sent{ChallanID: jobwork.ID(newID()), TenantID: tid, JobWorkerID: sup, At: at}, "purchase.job_work_sent.v1"},
		{jobwork.Received{ChallanID: jobwork.ID(newID()), TenantID: tid, JobWorkerID: sup, At: at}, "purchase.job_work_received.v1"},
	} {
		e, err := integrationevents.FromDomainEvent(tc.event)
		require.NoError(t, err, tc.want)
		require.Equal(t, tc.want, e.Topic())
		require.Equal(t, at, e.OccurredAt(), tc.want)
		require.Equal(t, uuid.MustParse(tid.String()), e.(integrationevents.TenantScoped).TenantID(), tc.want)
	}
}

func TestFromDomainEvent_PanicsOnUnmapped(t *testing.T) {
	t.Parallel()
	require.Panics(t, func() { _, _ = integrationevents.FromDomainEvent(struct{}{}) })
}

func TestFromDomainEvent_BadID(t *testing.T) {
	t.Parallel()
	_, err := integrationevents.FromDomainEvent(bill.Paid{BillID: "nope", TenantID: tenant.ID(newID()), At: at})
	require.ErrorIs(t, err, integrationevents.ErrInvalidUUID)
}

// The Registered events of one write become one event of N items: a chunk is one event, by hand is one item.
func TestFromDomainEvents_BatchesTheRegisteredSuppliersOfOneImport(t *testing.T) {
	t.Parallel()
	tid := tenant.ID(newID())
	imp := uuid.New()
	origin := func(key string) *bulkimport.Origin {
		o, err := bulkimport.NewOrigin(imp, key)
		require.NoError(t, err)
		return &o
	}
	reg := func(src supplier.Source, o *bulkimport.Origin) supplier.Registered {
		return supplier.Registered{SupplierID: supplier.ID(newID()), TenantID: tid, Source: src, Origin: o, Kind: supplier.KindPacking, At: at}
	}
	a, b, manual := reg(supplier.SourceImport, origin("A")), reg(supplier.SourceImport, origin("B")), reg(supplier.SourceManual, nil)
	other := supplier.Updated{SupplierID: supplier.ID(newID()), TenantID: tid, At: at}

	out, err := integrationevents.FromDomainEvents([]any{a, other, b, manual})
	require.NoError(t, err)
	require.Len(t, out, 3, "the two imported suppliers share one event")
	imported := out[0].(integrationevents.SuppliersRegisteredV1)
	require.Equal(t, "import", imported.Source)
	require.Equal(t, imp, imported.ImportID)
	require.Len(t, imported.Items, 2)
	require.Equal(t, a.SupplierID.String(), imported.Items[0].SupplierID.String())
	require.Equal(t, "purchase.supplier_updated.v1", out[1].Topic())
	byHand := out[2].(integrationevents.SuppliersRegisteredV1)
	require.Equal(t, "manual", byHand.Source)
	require.Zero(t, byHand.ImportID)
	require.Len(t, byHand.Items, 1)
}

func TestFromDomainEvents_BatchesTheOpeningPayablesOfOneImport(t *testing.T) {
	t.Parallel()
	tid := tenant.ID(newID())
	imp := uuid.New()
	posted := func(key string, paise int64) openingpayable.Registered {
		o, err := bulkimport.NewOrigin(imp, key)
		require.NoError(t, err)
		return openingpayable.Registered{PayableID: openingpayable.ID(newID()), TenantID: tid, SupplierID: newID(), OpenPaise: paise, Origin: &o, At: at}
	}
	a, b := posted("A", 1500), posted("B", -400)
	other := supplier.Updated{SupplierID: supplier.ID(newID()), TenantID: tid, At: at}

	out, err := integrationevents.FromDomainEvents([]any{a, other, b})
	require.NoError(t, err)
	require.Len(t, out, 2, "the two entries of one import share one event")
	got := out[0].(integrationevents.OpeningPayablesPostedV1)
	require.Equal(t, "purchase.opening_payables_posted.v1", got.Topic())
	require.Equal(t, imp, got.ImportID)
	require.Len(t, got.Items, 2)
	require.Equal(t, a.PayableID.String(), got.Items[0].PayableID.String())
	require.Equal(t, a.SupplierID, got.Items[0].SupplierID.String())
	require.Equal(t, int64(-400), got.Items[1].OpenPaise)
	require.Equal(t, "purchase.supplier_updated.v1", out[1].Topic())
}
