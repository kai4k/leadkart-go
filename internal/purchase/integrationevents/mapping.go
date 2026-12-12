package integrationevents

import (
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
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
	for _, from := range []func(any) (Event, bool, error){fromSupplier, fromMaterial, fromPurchaseOrder, fromReceiptAndBill, fromPaymentNoteAndJobWork, fromOpeningPayable} {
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
	default:
		return nil, false, nil
	}
	return ev, true, err
}

// fromReceiptAndBill maps the facts of a goods receipt and a bill; ok is false for any other event.
func fromReceiptAndBill(d any) (ev Event, ok bool, err error) {
	switch e := d.(type) {
	case goodsreceipt.Posted:
		ev, err = mapDoc(e.ReceiptID.String(), e.TenantID.String(), e.SupplierID, func(id, t, s uuid.UUID) Event {
			return GoodsReceivedV1{ReceiptID: id, TenantIDClaim: t, SupplierID: s, OccurredAtUTC: e.At.UTC()}
		})
	case goodsreceipt.Billed:
		ev, err = mapDoc(e.ReceiptID.String(), e.TenantID.String(), e.SupplierID, func(id, t, s uuid.UUID) Event {
			return GoodsReceiptBilledV1{ReceiptID: id, TenantIDClaim: t, SupplierID: s, OccurredAtUTC: e.At.UTC()}
		})
	case bill.Posted:
		ev, err = mapDoc(e.BillID.String(), e.TenantID.String(), e.SupplierID, func(id, t, s uuid.UUID) Event {
			return BillPostedV1{BillID: id, TenantIDClaim: t, SupplierID: s, OccurredAtUTC: e.At.UTC()}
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
	case payment.AdvanceApplied:
		ev, err = mapDoc(e.PaymentID.String(), e.TenantID.String(), e.SupplierID, func(id, t, s uuid.UUID) Event {
			return AdvanceAppliedV1{PaymentID: id, TenantIDClaim: t, SupplierID: s, AmountPaise: e.AmountPaise, OccurredAtUTC: e.At.UTC()}
		})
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

// FromDomainEvents maps the events of one write and batches what the design batches (design
// 2026-12-12 §4.8): the Registered events of suppliers that share a company, a source and an import
// become one [SuppliersRegisteredV1], and an import's opening payables one [OpeningPayablesPostedV1] (AddMany drains N items; Add drains one), placed where the first of
// them stood. Every other fact stays its own event, in order.
func FromDomainEvents(ds []any) ([]Event, error) {
	type slot struct {
		ev    Event
		batch int // an index into batches, or -1
	}
	slots := make([]slot, 0, len(ds))
	var batches []batchable
	at := map[batchKey]int{} // the batch's index in batches
	for _, d := range ds {
		ev, err := FromDomainEvent(d)
		if err != nil {
			return nil, err
		}
		batch, ok := ev.(batchable)
		if !ok {
			slots = append(slots, slot{ev: ev, batch: -1})
			continue
		}
		k := batch.batchKey()
		if i, seen := at[k]; seen {
			batches[i] = batches[i].merge(batch)
			continue
		}
		at[k] = len(batches)
		slots = append(slots, slot{batch: len(batches)})
		batches = append(batches, batch)
	}
	out := make([]Event, len(slots))
	for i, s := range slots {
		if s.batch >= 0 {
			out[i] = batches[s.batch]
		} else {
			out[i] = s.ev
		}
	}
	return out, nil
}

// parseUUID parses and returns ErrInvalidUUID on failure.
func parseUUID(name, s string) (uuid.UUID, error) {
	u, err := uuid.Parse(s)
	if err != nil {
		return uuid.Nil, fmt.Errorf("%w: %s=%q: %w", ErrInvalidUUID, name, s, err)
	}
	return u, nil
}
