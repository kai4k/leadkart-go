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

// FromDomainEvent translates a recognised Purchase domain event into its canonical integration event.
// Used by the repository adapters' drain helpers. Panics on an UNKNOWN domain event type: programmer
// error, fail loud (the same stance as the other modules' mappers).
func FromDomainEvent(d any) (Event, error) {
	switch e := d.(type) {
	case supplier.ChangedEvent:
		id, t, _, err := ids(e.SupplierID.String(), e.TenantID.String(), "")
		return SupplierChangedV1{SupplierID: id, TenantIDClaim: t, Action: e.Action, OccurredAtUTC: e.At.UTC()}, err
	case material.ChangedEvent:
		id, t, _, err := ids(e.MaterialID.String(), e.TenantID.String(), "")
		return MaterialChangedV1{MaterialID: id, TenantIDClaim: t, Action: e.Action, OccurredAtUTC: e.At.UTC()}, err
	case purchaseorder.ChangedEvent:
		id, t, s, err := ids(e.OrderID.String(), e.TenantID.String(), e.SupplierID)
		if e.Action == purchaseorder.ActionPlaced {
			return PurchaseOrderPlacedV1{OrderID: id, TenantIDClaim: t, SupplierID: s, OccurredAtUTC: e.At.UTC()}, err
		}
		return PurchaseOrderChangedV1{OrderID: id, TenantIDClaim: t, SupplierID: s, Action: e.Action, OccurredAtUTC: e.At.UTC()}, err
	case goodsreceipt.ChangedEvent:
		id, t, s, err := ids(e.ReceiptID.String(), e.TenantID.String(), e.SupplierID)
		if e.Action == goodsreceipt.ActionPosted {
			return GoodsReceivedV1{ReceiptID: id, TenantIDClaim: t, SupplierID: s, OccurredAtUTC: e.At.UTC()}, err
		}
		return GoodsReceiptBilledV1{ReceiptID: id, TenantIDClaim: t, SupplierID: s, OccurredAtUTC: e.At.UTC()}, err
	case bill.ChangedEvent:
		id, t, s, err := ids(e.BillID.String(), e.TenantID.String(), e.SupplierID)
		if e.Action == bill.ActionPosted {
			return BillPostedV1{BillID: id, TenantIDClaim: t, SupplierID: s, OccurredAtUTC: e.At.UTC()}, err
		}
		return BillChangedV1{BillID: id, TenantIDClaim: t, SupplierID: s, Action: e.Action, OccurredAtUTC: e.At.UTC()}, err
	case payment.ChangedEvent:
		id, t, s, err := ids(e.PaymentID.String(), e.TenantID.String(), e.SupplierID)
		if e.Action == payment.ActionRecorded {
			return SupplierPaidV1{PaymentID: id, TenantIDClaim: t, SupplierID: s, AmountPaise: e.AmountPaise, OccurredAtUTC: e.At.UTC()}, err
		}
		return PaymentChangedV1{PaymentID: id, TenantIDClaim: t, SupplierID: s, Action: e.Action, AmountPaise: e.AmountPaise, OccurredAtUTC: e.At.UTC()}, err
	case debitnote.ChangedEvent:
		id, t, s, err := ids(e.NoteID.String(), e.TenantID.String(), e.SupplierID)
		if e.Action == debitnote.ActionIssued {
			return DebitNoteIssuedV1{NoteID: id, TenantIDClaim: t, SupplierID: s, OccurredAtUTC: e.At.UTC()}, err
		}
		return DebitNoteChangedV1{NoteID: id, TenantIDClaim: t, SupplierID: s, Action: e.Action, OccurredAtUTC: e.At.UTC()}, err
	case jobwork.ChangedEvent:
		id, t, w, err := ids(e.ChallanID.String(), e.TenantID.String(), e.JobWorkerID)
		return JobWorkChangedV1{ChallanID: id, TenantIDClaim: t, JobWorkerID: w, Action: e.Action, OccurredAtUTC: e.At.UTC()}, err
	default:
		panic(fmt.Sprintf("purchase integrationevents: unmapped domain event %T", d))
	}
}

// parseUUID parses and returns ErrInvalidUUID on failure.
func parseUUID(name, s string) (uuid.UUID, error) {
	u, err := uuid.Parse(s)
	if err != nil {
		return uuid.Nil, fmt.Errorf("%w: %s=%q: %w", ErrInvalidUUID, name, s, err)
	}
	return u, nil
}
