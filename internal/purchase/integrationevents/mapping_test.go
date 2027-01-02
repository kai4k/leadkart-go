package integrationevents_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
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
	tid, sup := tenancy.ID(newID()), newID()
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
		{goodsreceipt.Recorded{ReceiptID: goodsreceipt.ID(newID()), TenantID: tid, NumberSeq: 7, SupplierID: sup, RecordedBy: memberid.ID(newID()), At: at}, "purchase.goods_receipt_recorded.v1"},
		{goodsreceipt.Failed{ReceiptID: goodsreceipt.ID(newID()), TenantID: tid, NumberSeq: 7, Failure: goodsreceipt.Failure{Code: goodsreceipt.FailureBatchExpired, LineNo: 1}, RequestedBy: memberid.ID(newID()), At: at}, "purchase.goods_receipt_failed.v1"},
		{debitnote.Recorded{NoteID: debitnote.ID(newID()), TenantID: tid, NumberSeq: 3, SupplierID: sup, RecordedBy: memberid.ID(newID()), At: at}, "purchase.debit_note_recorded.v1"},
		{debitnote.Failed{NoteID: debitnote.ID(newID()), TenantID: tid, NumberSeq: 3, Failure: debitnote.Failure{Code: debitnote.FailureBatchNotFound}, RequestedBy: memberid.ID(newID()), At: at}, "purchase.debit_note_failed.v1"},
		{openingpayable.Registered{PayableID: openingpayable.ID(newID()), TenantID: tid, SupplierID: sup, OpenPaise: 5, At: at}, "purchase.opening_payables_posted.v1"},
		{payment.Recorded{PaymentID: payment.ID(newID()), TenantID: tid, SupplierID: sup, AmountPaise: 5, At: at}, "purchase.supplier_paid.v1"},
		{debitnote.Issued{NoteID: debitnote.ID(newID()), TenantID: tid, SupplierID: sup, At: at}, "purchase.debit_note_issued.v1"},
		{debitnote.CreditNoteRecorded{NoteID: debitnote.ID(newID()), TenantID: tid, SupplierID: sup, At: at}, "purchase.credit_note_recorded.v1"},
		{jobwork.Sent{ChallanID: jobwork.ID(newID()), TenantID: tid, JobWorkerID: sup, At: at}, "purchase.job_work_sent.v1"},
		{jobwork.Received{ChallanID: jobwork.ID(newID()), TenantID: tid, JobWorkerID: sup, At: at}, "purchase.job_work_received.v1"},
		{jobwork.Cancelled{ChallanID: jobwork.ID(newID()), TenantID: tid, JobWorkerID: sup, At: at}, "purchase.job_work_cancelled.v1"},
		{jobwork.ReceiptCancelled{ChallanID: jobwork.ID(newID()), TenantID: tid, JobWorkerID: sup, At: at}, "purchase.job_work_receipt_cancelled.v1"},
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
	_, err := integrationevents.FromDomainEvent(bill.Paid{BillID: "nope", TenantID: tenancy.ID(newID()), At: at})
	require.ErrorIs(t, err, integrationevents.ErrInvalidUUID)
}

// The Registered events of one write become one event of N items: a chunk is one event, by hand is one item.
func TestFromDomainEvents_BatchesTheRegisteredSuppliersOfOneImport(t *testing.T) {
	t.Parallel()
	tid := tenancy.ID(newID())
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
	tid := tenancy.ID(newID())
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
	tid, sup, by := tenancy.ID(newID()), newID(), memberid.ID(newID())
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
	require.Equal(t, uuid.MustParse(by.String()), nf.RequestedByMembership)

	got, err = integrationevents.FromDomainEvent(bill.DebitReversed{BillID: bill.ID(newID()), TenantID: tid, SupplierID: sup, NoteID: batchB, AmountPaise: 840, At: at})
	require.NoError(t, err)
	require.EqualValues(t, 840, got.(integrationevents.BillDebitReversedV1).AmountPaise)
	require.Equal(t, uuid.MustParse(batchB), got.(integrationevents.BillDebitReversedV1).NoteID)
}

// Apply credit (spec 2026-12-14): each fact has its own topic, and its payload names what moved. A write's
// applications are one event of N items, in the order the write named them; the bill's payment reversed is its own
// fact, never purchase.bill_paid.v1.
func TestMapping_CreditEvents(t *testing.T) {
	t.Parallel()
	tid, sup, src := tenancy.ID(newID()), newID(), newID()
	appA, appB, rev := creditapplication.ID(newID()), creditapplication.ID(newID()), creditapplication.ID(newID())
	billID, openingID, payID := newID(), newID(), payment.ID(newID())

	got, err := integrationevents.FromDomainEvent(creditapplication.Applied{TenantID: tid, PartyID: sup, SourceKind: creditapplication.SourcePayment,
		SourceID: src, Items: []creditapplication.AppliedItem{
			{ApplicationID: appA, TargetKind: creditapplication.TargetBill, TargetID: billID, AmountPaise: 3_000},
			{ApplicationID: appB, TargetKind: creditapplication.TargetOpening, TargetID: openingID, AmountPaise: 700},
		}, At: at})
	require.NoError(t, err)
	require.Equal(t, "purchase.credit_applied.v1", got.Topic())
	require.Equal(t, integrationevents.CreditAppliedV1{TenantIDClaim: uuid.MustParse(tid.String()), SupplierID: uuid.MustParse(sup), SourceKind: "payment",
		SourceID: uuid.MustParse(src), Items: []integrationevents.CreditAppliedItem{
			{ApplicationID: uuid.MustParse(appA.String()), TargetKind: "bill", TargetID: uuid.MustParse(billID), AmountPaise: 3_000},
			{ApplicationID: uuid.MustParse(appB.String()), TargetKind: "opening", TargetID: uuid.MustParse(openingID), AmountPaise: 700},
		}, OccurredAtUTC: at}, got)

	got, err = integrationevents.FromDomainEvent(creditapplication.Reversed{TenantID: tid, ApplicationID: appA, ReversalID: rev, PartyID: sup,
		SourceKind: creditapplication.SourceDebitNote, SourceID: src, TargetKind: creditapplication.TargetBill, TargetID: billID, AmountPaise: 3_000,
		Reason: "applied to the wrong bill", At: at})
	require.NoError(t, err)
	require.Equal(t, "purchase.credit_application_reversed.v1", got.Topic())
	require.Equal(t, integrationevents.CreditApplicationReversedV1{TenantIDClaim: uuid.MustParse(tid.String()), SupplierID: uuid.MustParse(sup),
		ApplicationID: uuid.MustParse(appA.String()), ReversalID: uuid.MustParse(rev.String()), SourceKind: "debit_note", SourceID: uuid.MustParse(src),
		TargetKind: "bill", TargetID: uuid.MustParse(billID), AmountPaise: 3_000, Reason: "applied to the wrong bill", OccurredAtUTC: at}, got)

	got, err = integrationevents.FromDomainEvent(payment.Cancelled{PaymentID: payID, TenantID: tid, SupplierID: sup, AmountPaise: 9_000,
		Reason: "keyed twice", At: at})
	require.NoError(t, err)
	require.Equal(t, "purchase.payment_cancelled.v1", got.Topic())
	require.Equal(t, integrationevents.PaymentCancelledV1{TenantIDClaim: uuid.MustParse(tid.String()), PaymentID: uuid.MustParse(payID.String()),
		SupplierID: uuid.MustParse(sup), AmountPaise: 9_000, Reason: "keyed twice", OccurredAtUTC: at}, got)

	got, err = integrationevents.FromDomainEvent(bill.PaymentReversed{BillID: bill.ID(billID), TenantID: tid, SupplierID: sup, AmountPaise: 3_000, At: at})
	require.NoError(t, err)
	require.Equal(t, "purchase.bill_payment_reversed.v1", got.Topic())
	require.Equal(t, integrationevents.BillPaymentReversedV1{TenantIDClaim: uuid.MustParse(tid.String()), BillID: uuid.MustParse(billID),
		SupplierID: uuid.MustParse(sup), AmountPaise: 3_000, OccurredAtUTC: at}, got)

	_, err = integrationevents.FromDomainEvent(creditapplication.Applied{TenantID: tid, PartyID: sup, SourceKind: creditapplication.SourcePayment,
		SourceID: src, Items: []creditapplication.AppliedItem{{ApplicationID: "nope", TargetKind: creditapplication.TargetBill, TargetID: billID, AmountPaise: 1}}, At: at})
	require.ErrorIs(t, err, integrationevents.ErrInvalidUUID, "an item's malformed id is refused, never published")

	for _, e := range integrationevents.Catalogue() {
		require.NotEqual(t, "purchase.advance_applied.v1", e.Topic(), "retired under ADR 0082: its fact is purchase.credit_applied.v1")
	}
}

// The receipt-cancel saga's facts map field by field: the cancel attempt is Inventory's request id, a receipt
// without an order carries none, and a refusal carries the batch it names.
func TestMapping_GoodsReceiptCancelEvents(t *testing.T) {
	t.Parallel()
	rid, tid, attempt, member, batch, mat := newID(), newID(), newID(), newID(), newID(), newID()
	materials := []goodsreceipt.MaterialQty{{MaterialID: mat, Quantity: 3}}
	wantMaterials := []integrationevents.ReceiptMaterial{{MaterialID: uuid.MustParse(mat), Quantity: 3}}
	for _, tc := range []struct {
		event goodsreceipt.Event
		want  integrationevents.Event
	}{
		{
			goodsreceipt.CancelStarted{ReceiptID: goodsreceipt.ID(rid), TenantID: tenancy.ID(tid), NumberSeq: 7, AttemptID: attempt,
				Materials: materials, RequestedBy: memberid.ID(member), At: at},
			integrationevents.GoodsReceiptCancelStartedV1{AttemptID: uuid.MustParse(attempt), ReceiptID: uuid.MustParse(rid), Number: "GRN-0007",
				Materials: wantMaterials, RequestedByMembership: uuid.MustParse(member), TenantIDClaim: uuid.MustParse(tid), OccurredAtUTC: at},
		},
		{
			goodsreceipt.CancelRequested{ReceiptID: goodsreceipt.ID(rid), TenantID: tenancy.ID(tid), NumberSeq: 7, AttemptID: attempt,
				Batches: []goodsreceipt.ReversedBatch{{BatchID: batch, Quantity: 5, CostPaise: 900}}, RequestedBy: memberid.ID(member), At: at},
			integrationevents.GoodsReceiptCancelRequestedV1{RequestID: uuid.MustParse(attempt), ReceiptID: uuid.MustParse(rid), Number: "GRN-0007",
				Batches:               []integrationevents.ReversedBatch{{BatchID: uuid.MustParse(batch), Quantity: 5, CostPaise: 900}},
				RequestedByMembership: uuid.MustParse(member), TenantIDClaim: uuid.MustParse(tid), OccurredAtUTC: at},
		},
		{
			goodsreceipt.Abandoned{ReceiptID: goodsreceipt.ID(rid), TenantID: tenancy.ID(tid), RequestID: attempt, Cancel: true, RequestedBy: memberid.ID(member), At: at},
			integrationevents.StockRequestAbandonedV1{RequestID: uuid.MustParse(attempt), Kind: "purchase_reversal", SourceID: uuid.MustParse(rid),
				AbandonedByMembership: uuid.MustParse(member), TenantIDClaim: uuid.MustParse(tid), OccurredAtUTC: at},
		},
		{
			goodsreceipt.Abandoned{ReceiptID: goodsreceipt.ID(rid), TenantID: tenancy.ID(tid), RequestID: rid, RequestedBy: memberid.ID(member), At: at},
			integrationevents.StockRequestAbandonedV1{RequestID: uuid.MustParse(rid), Kind: "purchase_receipt", SourceID: uuid.MustParse(rid),
				AbandonedByMembership: uuid.MustParse(member), TenantIDClaim: uuid.MustParse(tid), OccurredAtUTC: at},
		},
		{
			goodsreceipt.Cancelled{ReceiptID: goodsreceipt.ID(rid), TenantID: tenancy.ID(tid), NumberSeq: 7, Reason: "wrong supplier",
				CancelledBy: memberid.ID(member), At: at},
			integrationevents.GoodsReceiptCancelledV1{ReceiptID: uuid.MustParse(rid), Number: "GRN-0007", Reason: "wrong supplier",
				CancelledByMembership: uuid.MustParse(member), TenantIDClaim: uuid.MustParse(tid), OccurredAtUTC: at},
		},
		{
			goodsreceipt.CancelFailed{ReceiptID: goodsreceipt.ID(rid), TenantID: tenancy.ID(tid), NumberSeq: 7, AttemptID: attempt,
				Code: "insufficient_stock", BatchID: batch, BatchNumber: "B1", ShortQty: 2, RestoreMaterials: true, Materials: materials, At: at},
			integrationevents.GoodsReceiptCancelFailedV1{AttemptID: uuid.MustParse(attempt), ReceiptID: uuid.MustParse(rid), Number: "GRN-0007",
				Reason: "insufficient_stock", BatchID: uuid.MustParse(batch), BatchNumber: "B1", ShortQty: 2, RestoreMaterials: true,
				Materials: wantMaterials, TenantIDClaim: uuid.MustParse(tid), OccurredAtUTC: at},
		},
	} {
		got, err := integrationevents.FromDomainEvent(tc.event)
		require.NoError(t, err)
		require.Equal(t, tc.want, got)
	}
}
