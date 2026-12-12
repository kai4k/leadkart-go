package integrationevents_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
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
		{goodsreceipt.Received{ReceiptID: goodsreceipt.ID(newID()), TenantID: tid, SupplierID: sup, At: at}, "purchase.goods_received.v1"},
		{goodsreceipt.Billed{ReceiptID: goodsreceipt.ID(newID()), TenantID: tid, SupplierID: sup, At: at}, "purchase.goods_receipt_billed.v1"},
		{bill.Posted{BillID: bill.ID(newID()), TenantID: tid, SupplierID: sup, At: at}, "purchase.bill_posted.v1"},
		{bill.VarianceAccepted{BillID: bill.ID(newID()), TenantID: tid, SupplierID: sup, At: at}, "purchase.bill_variance_accepted.v1"},
		{bill.Paid{BillID: bill.ID(newID()), TenantID: tid, SupplierID: sup, At: at}, "purchase.bill_paid.v1"},
		{bill.Debited{BillID: bill.ID(newID()), TenantID: tid, SupplierID: sup, At: at}, "purchase.bill_debited.v1"},
		{bill.DebitReversed{BillID: bill.ID(newID()), TenantID: tid, SupplierID: sup, NoteID: newID(), AmountPaise: 5, At: at}, "purchase.bill_debit_reversed.v1"},
		{purchaseorder.ReceiptReversed{OrderID: purchaseorder.ID(newID()), ReceiptID: newID(), TenantID: tid, SupplierID: sup, At: at}, "purchase.po_receipt_reversed.v1"},
		{goodsreceipt.Recorded{ReceiptID: goodsreceipt.ID(newID()), TenantID: tid, NumberSeq: 7, SupplierID: sup, RecordedBy: membership.ID(newID()), At: at}, "purchase.goods_receipt_recorded.v1"},
		{goodsreceipt.Failed{ReceiptID: goodsreceipt.ID(newID()), TenantID: tid, NumberSeq: 7, Failure: goodsreceipt.Failure{Code: goodsreceipt.FailureBatchExpired, LineNo: 1}, RequestedBy: membership.ID(newID()), At: at}, "purchase.goods_receipt_failed.v1"},
		{debitnote.Recorded{NoteID: debitnote.ID(newID()), TenantID: tid, NumberSeq: 3, SupplierID: sup, RecordedBy: membership.ID(newID()), At: at}, "purchase.debit_note_recorded.v1"},
		{debitnote.Failed{NoteID: debitnote.ID(newID()), TenantID: tid, NumberSeq: 3, Failure: debitnote.Failure{Code: debitnote.FailureBatchNotFound}, RequestedBy: membership.ID(newID()), At: at}, "purchase.debit_note_failed.v1"},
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

// The two requests carry what Inventory decides on: the receipt's product lines as typed on the carton, the note's
// returns per batch, the number the movements keep, and the member who asked.
func TestFromDomainEvent_TheRequestsCarryWhatInventoryDecidesOn(t *testing.T) {
	t.Parallel()
	tid, sup, by := tenant.ID(newID()), newID(), membership.ID(newID())
	product, batchA, batchB := newID(), newID(), newID()
	mfg, exp := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC), time.Date(2028, 8, 31, 0, 0, 0, 0, time.UTC)

	got, err := integrationevents.FromDomainEvent(goodsreceipt.Recorded{ReceiptID: goodsreceipt.ID(newID()), TenantID: tid, NumberSeq: 12, SupplierID: sup,
		Lines: []goodsreceipt.RecordedLine{{LineNo: 2, ItemID: product, BatchNumber: "B-77", MfgDate: mfg, ExpiryDate: exp, ManufacturerName: "Sun",
			ManufacturingLicenceNumber: "MFG/1", MRPPaise: 12000, LandedRatePaise: 4000, Quantity: 125}}, RecordedBy: by, At: at})
	require.NoError(t, err)
	rec := got.(integrationevents.GoodsReceiptRecordedV1)
	require.Equal(t, "GRN-0012", rec.Number)
	require.Equal(t, uuid.MustParse(by.String()), rec.RecordedByMembership)
	require.Equal(t, uuid.MustParse(sup), rec.SupplierID)
	require.Equal(t, []integrationevents.RecordedReceiptLine{{LineNo: 2, ProductID: uuid.MustParse(product), BatchNumber: "B-77", ManufactureDate: mfg,
		ExpiryDate: exp, ManufacturerName: "Sun", ManufacturingLicenceNumber: "MFG/1", MRPPaise: 12000, LandedRatePaise: 4000, Quantity: 125}}, rec.Lines)

	got, err = integrationevents.FromDomainEvent(debitnote.Recorded{NoteID: debitnote.ID(newID()), TenantID: tid, NumberSeq: 4, SupplierID: sup,
		Returns: []debitnote.Return{{BatchID: batchA, Quantity: 20}, {BatchID: batchB, Quantity: 5}}, RecordedBy: by, At: at})
	require.NoError(t, err)
	note := got.(integrationevents.DebitNoteRecordedV1)
	require.Equal(t, "DN-0004", note.Number)
	require.Equal(t, []integrationevents.RecordedReturn{{BatchID: uuid.MustParse(batchA), Quantity: 20}, {BatchID: uuid.MustParse(batchB), Quantity: 5}}, note.Returns)

	got, err = integrationevents.FromDomainEvent(goodsreceipt.Failed{ReceiptID: goodsreceipt.ID(newID()), TenantID: tid, NumberSeq: 12,
		Failure: goodsreceipt.Failure{Code: goodsreceipt.FailureInvalidBatch, LineNo: 2, Field: "manufacturer_name", FieldCode: "required"}, RequestedBy: by, At: at})
	require.NoError(t, err)
	failed := got.(integrationevents.GoodsReceiptFailedV1)
	require.Equal(t, integrationevents.GoodsReceiptFailedV1{ReceiptID: failed.ReceiptID, Number: "GRN-0012", Reason: "invalid_batch", LineNo: 2,
		Field: "manufacturer_name", FieldCode: "required", RequestedByMembership: uuid.MustParse(by.String()), TenantIDClaim: failed.TenantIDClaim, OccurredAtUTC: at}, failed)

	got, err = integrationevents.FromDomainEvent(debitnote.Failed{NoteID: debitnote.ID(newID()), TenantID: tid, NumberSeq: 4,
		Failure: debitnote.Failure{Code: debitnote.FailureNotQuarantined, BatchID: batchA}, RequestedBy: by, At: at})
	require.NoError(t, err)
	nf := got.(integrationevents.DebitNoteFailedV1)
	require.Equal(t, "not_quarantined", nf.Reason)
	require.Equal(t, uuid.MustParse(batchA), nf.BatchID)
	require.Equal(t, "DN-0004", nf.Number)

	got, err = integrationevents.FromDomainEvent(bill.DebitReversed{BillID: bill.ID(newID()), TenantID: tid, SupplierID: sup, NoteID: batchB, AmountPaise: 840, At: at})
	require.NoError(t, err)
	require.EqualValues(t, 840, got.(integrationevents.BillDebitReversedV1).AmountPaise)
	require.Equal(t, uuid.MustParse(batchB), got.(integrationevents.BillDebitReversedV1).NoteID)
}
