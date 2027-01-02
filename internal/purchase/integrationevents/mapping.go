package integrationevents

import (
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"

	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/docnumber"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/jobwork"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/material"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/purchaseorder"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// ErrInvalidUUID is returned when a domain ID string fails to parse as a UUID. Normally impossible:
// aggregates validate IDs at construction.
var ErrInvalidUUID = errors.New("purchase integrationevents: invalid uuid")

// ids parses a document id, the company and the supplier of one event.
func ids(doc, company, supplierID string) (d, t, s uuid.UUID, err error) {
	if d, err = parseUUID("id", doc); err != nil {
		return
	}
	if t, err = parseUUID("tenant_id", company); err != nil {
		return
	}
	if supplierID != "" {
		s, err = parseUUID("supplier_id", supplierID)
	}
	return
}

// FromDomainEvent translates a recognised Purchase domain event into its canonical integration event:
// one type per fact (design 2026-12-12 §4.6). Used by the repository adapters' drain helpers. Panics on
// an UNKNOWN domain event type: programmer error, fail loud (the same stance as the other modules' mappers).
// A supplier's Registered maps to a [SuppliersRegisteredV1] of one item; [FromDomainEvents] batches them.
func FromDomainEvent(d any) (Event, error) {
	for _, from := range []func(any) (Event, bool, error){fromSupplier, fromMaterial, fromPurchaseOrder, fromReceiptAndBill, fromReceiptCancel, fromPaymentNoteAndJobWork, fromOpeningPayable, fromCreditApplication} {
		if ev, ok, err := from(d); ok {
			return ev, err
		}
	}
	panic(fmt.Sprintf("purchase integrationevents: unmapped domain event %T", d))
}

// fromSupplier maps the facts of a supplier; ok is false for any other event.
func fromSupplier(d any) (ev Event, ok bool, err error) {
	switch e := d.(type) {
	case supplier.Registered:
		ev, err = suppliersRegistered(e)
	case supplier.Updated:
		ev, err = mapOwn(e.SupplierID.String(), e.TenantID.String(), func(id, t uuid.UUID) Event {
			return SupplierUpdatedV1{SupplierID: id, TenantIDClaim: t, OccurredAtUTC: e.At.UTC()}
		})
	case supplier.Deactivated:
		ev, err = mapOwn(e.SupplierID.String(), e.TenantID.String(), func(id, t uuid.UUID) Event {
			return SupplierDeactivatedV1{SupplierID: id, TenantIDClaim: t, OccurredAtUTC: e.At.UTC()}
		})
	case supplier.Reactivated:
		ev, err = mapOwn(e.SupplierID.String(), e.TenantID.String(), func(id, t uuid.UUID) Event {
			return SupplierReactivatedV1{SupplierID: id, TenantIDClaim: t, OccurredAtUTC: e.At.UTC()}
		})
	default:
		return nil, false, nil
	}
	return ev, true, err
}

// fromMaterial maps the facts of a packing material; ok is false for any other event.
func fromMaterial(d any) (ev Event, ok bool, err error) {
	switch e := d.(type) {
	case material.Registered:
		ev, err = mapOwn(e.MaterialID.String(), e.TenantID.String(), func(id, t uuid.UUID) Event {
			return MaterialRegisteredV1{MaterialID: id, TenantIDClaim: t, OccurredAtUTC: e.At.UTC()}
		})
	case material.Updated:
		ev, err = mapOwn(e.MaterialID.String(), e.TenantID.String(), func(id, t uuid.UUID) Event {
			return MaterialUpdatedV1{MaterialID: id, TenantIDClaim: t, OccurredAtUTC: e.At.UTC()}
		})
	case material.Deactivated:
		ev, err = mapOwn(e.MaterialID.String(), e.TenantID.String(), func(id, t uuid.UUID) Event {
			return MaterialDeactivatedV1{MaterialID: id, TenantIDClaim: t, OccurredAtUTC: e.At.UTC()}
		})
	case material.Reactivated:
		ev, err = mapOwn(e.MaterialID.String(), e.TenantID.String(), func(id, t uuid.UUID) Event {
			return MaterialReactivatedV1{MaterialID: id, TenantIDClaim: t, OccurredAtUTC: e.At.UTC()}
		})
	case material.StockMoved:
		ev, err = mapOwn(e.MaterialID.String(), e.TenantID.String(), func(id, t uuid.UUID) Event {
			return MaterialStockMovedV1{MaterialID: id, TenantIDClaim: t, OccurredAtUTC: e.At.UTC()}
		})
	default:
		return nil, false, nil
	}
	return ev, true, err
}

// fromPurchaseOrder maps the facts of a purchase order; ok is false for any other event.
func fromPurchaseOrder(d any) (ev Event, ok bool, err error) {
	switch e := d.(type) {
	case purchaseorder.Drafted:
		ev, err = mapDoc(e.OrderID.String(), e.TenantID.String(), e.SupplierID, func(id, t, s uuid.UUID) Event {
			return PurchaseOrderDraftedV1{OrderID: id, TenantIDClaim: t, SupplierID: s, OccurredAtUTC: e.At.UTC()}
		})
	case purchaseorder.Edited:
		ev, err = mapDoc(e.OrderID.String(), e.TenantID.String(), e.SupplierID, func(id, t, s uuid.UUID) Event {
			return PurchaseOrderEditedV1{OrderID: id, TenantIDClaim: t, SupplierID: s, OccurredAtUTC: e.At.UTC()}
		})
	case purchaseorder.Placed:
		ev, err = mapDoc(e.OrderID.String(), e.TenantID.String(), e.SupplierID, func(id, t, s uuid.UUID) Event {
			return PurchaseOrderPlacedV1{OrderID: id, TenantIDClaim: t, SupplierID: s, OccurredAtUTC: e.At.UTC()}
		})
	case purchaseorder.Received:
		ev, err = mapDoc(e.OrderID.String(), e.TenantID.String(), e.SupplierID, func(id, t, s uuid.UUID) Event {
			return PurchaseOrderReceivedV1{OrderID: id, TenantIDClaim: t, SupplierID: s, OccurredAtUTC: e.At.UTC()}
		})
	case purchaseorder.ShortClosed:
		ev, err = mapDoc(e.OrderID.String(), e.TenantID.String(), e.SupplierID, func(id, t, s uuid.UUID) Event {
			return PurchaseOrderShortClosedV1{OrderID: id, TenantIDClaim: t, SupplierID: s, OccurredAtUTC: e.At.UTC()}
		})
	case purchaseorder.Cancelled:
		ev, err = mapDoc(e.OrderID.String(), e.TenantID.String(), e.SupplierID, func(id, t, s uuid.UUID) Event {
			return PurchaseOrderCancelledV1{OrderID: id, TenantIDClaim: t, SupplierID: s, OccurredAtUTC: e.At.UTC()}
		})
	case purchaseorder.ReceiptReversed:
		ev, err = poReceiptReversed(e)
	default:
		return nil, false, nil
	}
	return ev, true, err
}

// fromReceiptAndBill maps the facts of a goods receipt and a bill; ok is false for any other event.
func fromReceiptAndBill(d any) (ev Event, ok bool, err error) {
	switch e := d.(type) {
	case goodsreceipt.Received:
		ev, err = mapDoc(e.ReceiptID.String(), e.TenantID.String(), e.SupplierID, func(id, t, s uuid.UUID) Event {
			return GoodsReceivedV1{ReceiptID: id, TenantIDClaim: t, SupplierID: s, OccurredAtUTC: e.At.UTC()}
		})
	case goodsreceipt.Recorded:
		ev, err = goodsReceiptRecorded(e)
	case goodsreceipt.Failed:
		ev, err = goodsReceiptFailed(e)
	case goodsreceipt.Billed:
		ev, err = mapDoc(e.ReceiptID.String(), e.TenantID.String(), e.SupplierID, func(id, t, s uuid.UUID) Event {
			return GoodsReceiptBilledV1{ReceiptID: id, TenantIDClaim: t, SupplierID: s, OccurredAtUTC: e.At.UTC()}
		})
	case bill.Posted:
		ev, err = mapDoc(e.BillID.String(), e.TenantID.String(), e.SupplierID, func(id, t, s uuid.UUID) Event {
			return BillPostedV1{BillID: id, TenantIDClaim: t, SupplierID: s, OccurredAtUTC: e.At.UTC()}
		})
	case bill.Revised:
		ev, err = mapDoc(e.BillID.String(), e.TenantID.String(), e.SupplierID, func(id, t, s uuid.UUID) Event {
			return BillRevisedV1{BillID: id, TenantIDClaim: t, SupplierID: s, OccurredAtUTC: e.At.UTC()}
		})
	case bill.VarianceAccepted:
		ev, err = mapDoc(e.BillID.String(), e.TenantID.String(), e.SupplierID, func(id, t, s uuid.UUID) Event {
			return BillVarianceAcceptedV1{BillID: id, TenantIDClaim: t, SupplierID: s, OccurredAtUTC: e.At.UTC()}
		})
	case bill.Paid:
		ev, err = mapDoc(e.BillID.String(), e.TenantID.String(), e.SupplierID, func(id, t, s uuid.UUID) Event {
			return BillPaidV1{BillID: id, TenantIDClaim: t, SupplierID: s, OccurredAtUTC: e.At.UTC()}
		})
	case bill.Debited:
		ev, err = mapDoc(e.BillID.String(), e.TenantID.String(), e.SupplierID, func(id, t, s uuid.UUID) Event {
			return BillDebitedV1{BillID: id, TenantIDClaim: t, SupplierID: s, OccurredAtUTC: e.At.UTC()}
		})
	case bill.DebitReversed:
		ev, err = billDebitReversed(e)
	case bill.PaymentReversed:
		ev, err = mapDoc(e.BillID.String(), e.TenantID.String(), e.SupplierID, func(id, t, s uuid.UUID) Event {
			return BillPaymentReversedV1{TenantIDClaim: t, BillID: id, SupplierID: s, AmountPaise: e.AmountPaise, OccurredAtUTC: e.At.UTC()}
		})
	default:
		return nil, false, nil
	}
	return ev, true, err
}

// fromPaymentNoteAndJobWork maps the facts of a payment, a debit note and a job-work challan; ok is false for any other event.
func fromPaymentNoteAndJobWork(d any) (ev Event, ok bool, err error) {
	switch e := d.(type) {
	case payment.Recorded:
		ev, err = mapDoc(e.PaymentID.String(), e.TenantID.String(), e.SupplierID, func(id, t, s uuid.UUID) Event {
			return SupplierPaidV1{PaymentID: id, TenantIDClaim: t, SupplierID: s, AmountPaise: e.AmountPaise, OccurredAtUTC: e.At.UTC()}
		})
	case payment.Cancelled:
		ev, err = mapDoc(e.PaymentID.String(), e.TenantID.String(), e.SupplierID, func(id, t, s uuid.UUID) Event {
			return PaymentCancelledV1{TenantIDClaim: t, PaymentID: id, SupplierID: s, AmountPaise: e.AmountPaise, Reason: e.Reason, OccurredAtUTC: e.At.UTC()}
		})
	case debitnote.Cancelled:
		ev, err = debitNoteCancelled(e)
	case debitnote.Recorded:
		ev, err = debitNoteRecorded(e)
	case debitnote.Abandoned:
		ev, err = stockRequestAbandoned(AbandonedMakerReturn, e.NoteID.String(), e.NoteID.String(), e.TenantID, e.RequestedBy.String(), e.At)
	case debitnote.Failed:
		ev, err = debitNoteFailed(e)
	case debitnote.Issued:
		ev, err = mapDoc(e.NoteID.String(), e.TenantID.String(), e.SupplierID, func(id, t, s uuid.UUID) Event {
			return DebitNoteIssuedV1{NoteID: id, TenantIDClaim: t, SupplierID: s, OccurredAtUTC: e.At.UTC()}
		})
	case debitnote.CreditNoteRecorded:
		ev, err = mapDoc(e.NoteID.String(), e.TenantID.String(), e.SupplierID, func(id, t, s uuid.UUID) Event {
			return CreditNoteRecordedV1{NoteID: id, TenantIDClaim: t, SupplierID: s, OccurredAtUTC: e.At.UTC()}
		})
	case jobwork.Sent:
		ev, err = mapDoc(e.ChallanID.String(), e.TenantID.String(), e.JobWorkerID, func(id, t, w uuid.UUID) Event {
			return JobWorkSentV1{ChallanID: id, TenantIDClaim: t, JobWorkerID: w, OccurredAtUTC: e.At.UTC()}
		})
	case jobwork.Cancelled:
		ev, err = mapDoc(e.ChallanID.String(), e.TenantID.String(), e.JobWorkerID, func(id, t, w uuid.UUID) Event {
			return JobWorkCancelledV1{ChallanID: id, TenantIDClaim: t, JobWorkerID: w, OccurredAtUTC: e.At.UTC()}
		})
	case jobwork.ReceiptCancelled:
		ev, err = mapDoc(e.ChallanID.String(), e.TenantID.String(), e.JobWorkerID, func(id, t, w uuid.UUID) Event {
			return JobWorkReceiptCancelledV1{ChallanID: id, TenantIDClaim: t, JobWorkerID: w, OccurredAtUTC: e.At.UTC()}
		})
	case jobwork.Received:
		ev, err = mapDoc(e.ChallanID.String(), e.TenantID.String(), e.JobWorkerID, func(id, t, w uuid.UUID) Event {
			return JobWorkReceivedV1{ChallanID: id, TenantIDClaim: t, JobWorkerID: w, OccurredAtUTC: e.At.UTC()}
		})
	default:
		return nil, false, nil
	}
	return ev, true, err
}

// mapOwn maps a fact of an aggregate that names only itself and its company.
func mapOwn(id, company string, build func(id, tenant uuid.UUID) Event) (Event, error) {
	i, t, _, err := ids(id, company, "")
	return build(i, t), err
}

// fromOpeningPayable maps the fact of an opening payable; ok is false for any other event. A payable's
// Registered maps to an [OpeningPayablesPostedV1] of one item; [FromDomainEvents] batches them.
func fromOpeningPayable(d any) (ev Event, ok bool, err error) {
	if c, is := d.(openingpayable.Cancelled); is {
		id, t, s, err := ids(c.PayableID.String(), c.TenantID.String(), c.SupplierID)
		return OpeningPayableCancelledV1{TenantIDClaim: t, PayableID: id, SupplierID: s, OpenPaise: c.OpenPaise,
			Reason: c.Reason, OccurredAtUTC: c.At.UTC()}, true, err
	}
	e, is := d.(openingpayable.Registered)
	if !is {
		return nil, false, nil
	}
	id, t, s, err := ids(e.PayableID.String(), e.TenantID.String(), e.SupplierID)
	out := OpeningPayablesPostedV1{TenantIDClaim: t, OccurredAtUTC: e.At.UTC(),
		Items: []PostedPayable{{PayableID: id, SupplierID: s, OpenPaise: e.OpenPaise}}}
	if e.Origin != nil {
		out.ImportID = e.Origin.ImportID
	}
	return out, true, err
}

// fromCreditApplication maps the facts of a credit application; ok is false for any other event.
func fromCreditApplication(d any) (ev Event, ok bool, err error) {
	switch e := d.(type) {
	case creditapplication.Applied:
		ev, err = creditApplied(e)
	case creditapplication.Reversed:
		ev, err = creditApplicationReversed(e)
	default:
		return nil, false, nil
	}
	return ev, true, err
}

// creditApplied is one write's applications of one source, its items in the order the write named them.
func creditApplied(e creditapplication.Applied) (Event, error) {
	src, t, s, err := ids(e.SourceID, e.TenantID.String(), e.PartyID)
	if err != nil {
		return nil, err
	}
	items := make([]CreditAppliedItem, 0, len(e.Items))
	for _, it := range e.Items {
		app, aerr := parseUUID("application_id", it.ApplicationID.String())
		if aerr != nil {
			return nil, aerr
		}
		target, terr := parseUUID("target_id", it.TargetID)
		if terr != nil {
			return nil, terr
		}
		items = append(items, CreditAppliedItem{ApplicationID: app, TargetKind: string(it.TargetKind), TargetID: target, AmountPaise: it.AmountPaise})
	}
	return CreditAppliedV1{TenantIDClaim: t, SupplierID: s, SourceKind: string(e.SourceKind), SourceID: src, Items: items, OccurredAtUTC: e.At.UTC()}, nil
}

// creditApplicationReversed is the undoing of one application.
func creditApplicationReversed(e creditapplication.Reversed) (Event, error) {
	app, t, s, err := ids(e.ApplicationID.String(), e.TenantID.String(), e.PartyID)
	if err != nil {
		return nil, err
	}
	out := CreditApplicationReversedV1{TenantIDClaim: t, SupplierID: s, ApplicationID: app, SourceKind: string(e.SourceKind),
		TargetKind: string(e.TargetKind), AmountPaise: e.AmountPaise, Reason: e.Reason, OccurredAtUTC: e.At.UTC()}
	for _, f := range [...]struct {
		name, v string
		dst     *uuid.UUID
	}{{"reversal_id", e.ReversalID.String(), &out.ReversalID}, {"source_id", e.SourceID, &out.SourceID}, {"target_id", e.TargetID, &out.TargetID}} {
		if *f.dst, err = parseUUID(f.name, f.v); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// mapDoc maps a fact of a document that also names its supplier (or job worker).
func mapDoc(id, company, party string, build func(id, tenant, party uuid.UUID) Event) (Event, error) {
	i, t, p, err := ids(id, company, party)
	return build(i, t, p), err
}

// suppliersRegistered is a supplier's Registered as a batch of one.
func suppliersRegistered(e supplier.Registered) (Event, error) {
	id, t, _, err := ids(e.SupplierID.String(), e.TenantID.String(), "")
	out := SuppliersRegisteredV1{TenantIDClaim: t, Source: string(e.Source), OccurredAtUTC: e.At.UTC(),
		Items: []RegisteredSupplier{{SupplierID: id, Kind: string(e.Kind)}}}
	if e.Origin != nil {
		out.ImportID = e.Origin.ImportID
	}
	return out, err
}

// FromDomainEvents maps the events of one write and batches what the design batches (design 2026-12-12
// §4.8, [bulkimport.BatchEvents]): the Registered events that share a company, a source and an import
// become one event, placed where the first of them stood. Every other fact stays its own event, in order.
func FromDomainEvents(ds []any) ([]Event, error) {
	evs := make([]Event, 0, len(ds))
	for _, d := range ds {
		ev, err := FromDomainEvent(d)
		if err != nil {
			return nil, err
		}
		evs = append(evs, ev)
	}
	return bulkimport.BatchEvents(evs, batchKeyOf, mergeBatch), nil
}

// batchKeyOf is the batch an event belongs to; false for an event that stands alone.
func batchKeyOf(e Event) (batchKey, bool) {
	b, ok := e.(batchable)
	if !ok {
		return batchKey{}, false
	}
	return b.batchKey(), true
}

// mergeBatch folds a later event of a batch into the first.
func mergeBatch(first, later Event) Event {
	f, okFirst := first.(batchable)
	l, okLater := later.(batchable)
	if !okFirst || !okLater { // only batchable events reach here (batchKeyOf admitted them)
		return first
	}
	return f.merge(l)
}

// parseUUID parses and returns ErrInvalidUUID on failure.
func parseUUID(name, s string) (uuid.UUID, error) {
	u, err := uuid.Parse(s)
	if err != nil {
		return uuid.Nil, fmt.Errorf("%w: %s=%q: %w", ErrInvalidUUID, name, s, err)
	}
	return u, nil
}

// goodsReceiptRecorded is the request Inventory takes a receipt's product lines in on.
func goodsReceiptRecorded(e goodsreceipt.Recorded) (Event, error) {
	id, t, s, err := ids(e.ReceiptID.String(), e.TenantID.String(), e.SupplierID)
	if err != nil {
		return nil, err
	}
	by, err := parseUUID("recorded_by_membership", e.RecordedBy.String())
	if err != nil {
		return nil, err
	}
	lines := make([]RecordedReceiptLine, 0, len(e.Lines))
	for _, l := range e.Lines {
		product, perr := parseUUID("product_id", l.ItemID)
		if perr != nil {
			return nil, perr
		}
		lines = append(lines, RecordedReceiptLine{LineNo: l.LineNo, ProductID: product, BatchNumber: l.BatchNumber, ManufactureDate: l.MfgDate,
			ExpiryDate: l.ExpiryDate, ManufacturerName: l.ManufacturerName, ManufacturingLicenceNumber: l.ManufacturingLicenceNumber,
			MRPPaise: l.MRPPaise, LandedRatePaise: l.LandedRatePaise, Quantity: l.Quantity})
	}
	return GoodsReceiptRecordedV1{ReceiptID: id, Number: docnumber.Format(docnumber.KindGoodsReceipt, e.NumberSeq), SupplierID: s, Lines: lines,
		RecordedByMembership: by, TenantIDClaim: t, OccurredAtUTC: e.At.UTC()}, nil
}

// goodsReceiptFailed is the receipt's end when Inventory refused.
func goodsReceiptFailed(e goodsreceipt.Failed) (Event, error) {
	id, t, _, err := ids(e.ReceiptID.String(), e.TenantID.String(), "")
	if err != nil {
		return nil, err
	}
	by, err := parseUUID("requested_by_membership", e.RequestedBy.String())
	if err != nil {
		return nil, err
	}
	return GoodsReceiptFailedV1{ReceiptID: id, Number: docnumber.Format(docnumber.KindGoodsReceipt, e.NumberSeq), Reason: string(e.Failure.Code),
		LineNo: e.Failure.LineNo, Field: e.Failure.Field, FieldCode: e.Failure.FieldCode, RequestedByMembership: by, TenantIDClaim: t,
		OccurredAtUTC: e.At.UTC()}, nil
}

// stockRequestAbandoned is the request Inventory settles: refused if undecided, answered again if decided.
func stockRequestAbandoned(kind, requestID, sourceID string, tenant tenancy.ID, by string, at time.Time) (Event, error) {
	r, t, s, err := ids(requestID, tenant.String(), sourceID)
	if err != nil {
		return nil, err
	}
	m, err := parseUUID("abandoned_by_membership", by)
	if err != nil {
		return nil, err
	}
	return StockRequestAbandonedV1{RequestID: r, Kind: kind, SourceID: s, AbandonedByMembership: m, TenantIDClaim: t, OccurredAtUTC: at.UTC()}, nil
}

// debitNoteRecorded is the request Inventory sends a goods-return note's units back to the maker on.
func debitNoteRecorded(e debitnote.Recorded) (Event, error) {
	return recordedNote(e)
}

// recordedNote is the goods a note sends back, as Inventory is told of them.
func recordedNote(e debitnote.Recorded) (DebitNoteRecordedV1, error) {
	var none DebitNoteRecordedV1
	id, t, s, err := ids(e.NoteID.String(), e.TenantID.String(), e.SupplierID)
	if err != nil {
		return none, err
	}
	by, err := parseUUID("recorded_by_membership", e.RecordedBy.String())
	if err != nil {
		return none, err
	}
	returns := make([]RecordedReturn, 0, len(e.Returns))
	for _, r := range e.Returns {
		b, berr := parseUUID("batch_id", r.BatchID)
		if berr != nil {
			return none, berr
		}
		returns = append(returns, RecordedReturn{BatchID: b, Quantity: r.Quantity})
	}
	return DebitNoteRecordedV1{NoteID: id, Number: docnumber.Format(docnumber.KindDebitNote, e.NumberSeq), SupplierID: s, Returns: returns,
		RecordedByMembership: by, TenantIDClaim: t, OccurredAtUTC: e.At.UTC()}, nil
}

// debitNoteCancelled is the request Inventory takes a cancelled return's units back into quarantine on.
func debitNoteCancelled(e debitnote.Cancelled) (Event, error) {
	r, err := recordedNote(debitnote.Recorded{NoteID: e.NoteID, TenantID: e.TenantID, NumberSeq: e.NumberSeq,
		SupplierID: e.SupplierID, Returns: e.Returns, RecordedBy: e.CancelledBy, At: e.At})
	if err != nil {
		return nil, err
	}
	return DebitNoteCancelledV1{NoteID: r.NoteID, Number: r.Number, SupplierID: r.SupplierID, Returns: r.Returns,
		CancelledByMembership: r.RecordedByMembership, TenantIDClaim: r.TenantIDClaim, OccurredAtUTC: r.OccurredAtUTC}, nil
}

// debitNoteFailed is the note's end when Inventory refused.
func debitNoteFailed(e debitnote.Failed) (Event, error) {
	id, t, _, err := ids(e.NoteID.String(), e.TenantID.String(), "")
	if err != nil {
		return nil, err
	}
	by, err := parseUUID("requested_by_membership", e.RequestedBy.String())
	if err != nil {
		return nil, err
	}
	out := DebitNoteFailedV1{NoteID: id, Number: docnumber.Format(docnumber.KindDebitNote, e.NumberSeq), Reason: string(e.Failure.Code),
		RequestedByMembership: by, TenantIDClaim: t, OccurredAtUTC: e.At.UTC()}
	if e.Failure.BatchID != "" {
		if out.BatchID, err = parseUUID("batch_id", e.Failure.BatchID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// poReceiptReversed is the compensation of the over-receipt lock of a failed receipt.
func poReceiptReversed(e purchaseorder.ReceiptReversed) (Event, error) {
	id, t, _, err := ids(e.OrderID.String(), e.TenantID.String(), "")
	if err != nil {
		return nil, err
	}
	receipt, err := parseUUID("receipt_id", e.ReceiptID)
	if err != nil {
		return nil, err
	}
	return POReceiptReversedV1{OrderID: id, ReceiptID: receipt, TenantIDClaim: t, OccurredAtUTC: e.At.UTC()}, nil
}

// billDebitReversed is a debit put back on the bill: a failed note's compensation, or an undone application.
func billDebitReversed(e bill.DebitReversed) (Event, error) {
	id, t, _, err := ids(e.BillID.String(), e.TenantID.String(), "")
	if err != nil {
		return nil, err
	}
	note, err := parseUUID("note_id", e.NoteID)
	if err != nil {
		return nil, err
	}
	return BillDebitReversedV1{BillID: id, NoteID: note, AmountPaise: e.AmountPaise, TenantIDClaim: t, OccurredAtUTC: e.At.UTC()}, nil
}
