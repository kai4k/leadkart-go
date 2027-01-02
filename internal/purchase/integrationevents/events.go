package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// One integration event per fact (design 2026-12-12 §4.6): every type here names one thing that happened,
// with no discriminator field. The wire fields of one family share their names.

// PurchaseOrderDraftedV1 — a purchase order was drafted. Wire alias `purchase.po_drafted.v1`.
type PurchaseOrderDraftedV1 struct {
	OrderID       uuid.UUID `json:"order_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	SupplierID    uuid.UUID `json:"supplier_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (PurchaseOrderDraftedV1) Topic() string { return "purchase.po_drafted.v1" }

// OccurredAt returns the domain timestamp.
func (e PurchaseOrderDraftedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e PurchaseOrderDraftedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = PurchaseOrderDraftedV1{}
	_              = register(PurchaseOrderDraftedV1{})
)

// PurchaseOrderEditedV1 — a draft purchase order was edited. Wire alias `purchase.po_edited.v1`.
type PurchaseOrderEditedV1 struct {
	OrderID       uuid.UUID `json:"order_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	SupplierID    uuid.UUID `json:"supplier_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (PurchaseOrderEditedV1) Topic() string { return "purchase.po_edited.v1" }

// OccurredAt returns the domain timestamp.
func (e PurchaseOrderEditedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e PurchaseOrderEditedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = PurchaseOrderEditedV1{}
	_              = register(PurchaseOrderEditedV1{})
)

// PurchaseOrderPlacedV1 — a purchase order was sent to the supplier. Wire alias `purchase.po_placed.v1`.
type PurchaseOrderPlacedV1 struct {
	OrderID       uuid.UUID `json:"order_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	SupplierID    uuid.UUID `json:"supplier_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (PurchaseOrderPlacedV1) Topic() string { return "purchase.po_placed.v1" }

// OccurredAt returns the domain timestamp.
func (e PurchaseOrderPlacedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e PurchaseOrderPlacedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = PurchaseOrderPlacedV1{}
	_              = register(PurchaseOrderPlacedV1{})
)

// PurchaseOrderReceivedV1 — a purchase order was received in full. Wire alias `purchase.po_received.v1`.
type PurchaseOrderReceivedV1 struct {
	OrderID       uuid.UUID `json:"order_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	SupplierID    uuid.UUID `json:"supplier_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (PurchaseOrderReceivedV1) Topic() string { return "purchase.po_received.v1" }

// OccurredAt returns the domain timestamp.
func (e PurchaseOrderReceivedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e PurchaseOrderReceivedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = PurchaseOrderReceivedV1{}
	_              = register(PurchaseOrderReceivedV1{})
)

// PurchaseOrderShortClosedV1 — a purchase order was closed with part of it not received. Wire alias `purchase.po_short_closed.v1`.
type PurchaseOrderShortClosedV1 struct {
	OrderID       uuid.UUID `json:"order_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	SupplierID    uuid.UUID `json:"supplier_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (PurchaseOrderShortClosedV1) Topic() string { return "purchase.po_short_closed.v1" }

// OccurredAt returns the domain timestamp.
func (e PurchaseOrderShortClosedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e PurchaseOrderShortClosedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = PurchaseOrderShortClosedV1{}
	_              = register(PurchaseOrderShortClosedV1{})
)

// PurchaseOrderCancelledV1 — a purchase order was cancelled. Wire alias `purchase.po_cancelled.v1`.
type PurchaseOrderCancelledV1 struct {
	OrderID       uuid.UUID `json:"order_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	SupplierID    uuid.UUID `json:"supplier_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (PurchaseOrderCancelledV1) Topic() string { return "purchase.po_cancelled.v1" }

// OccurredAt returns the domain timestamp.
func (e PurchaseOrderCancelledV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e PurchaseOrderCancelledV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = PurchaseOrderCancelledV1{}
	_              = register(PurchaseOrderCancelledV1{})
)

// GoodsReceivedV1 — a goods receipt was posted and its stock came in. Wire alias `purchase.goods_received.v1`.
type GoodsReceivedV1 struct {
	ReceiptID     uuid.UUID `json:"receipt_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	SupplierID    uuid.UUID `json:"supplier_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (GoodsReceivedV1) Topic() string { return "purchase.goods_received.v1" }

// OccurredAt returns the domain timestamp.
func (e GoodsReceivedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e GoodsReceivedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = GoodsReceivedV1{}
	_              = register(GoodsReceivedV1{})
)

// GoodsReceiptBilledV1 — a bill took part of a receipt. Wire alias `purchase.goods_receipt_billed.v1`.
type GoodsReceiptBilledV1 struct {
	ReceiptID     uuid.UUID `json:"receipt_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	SupplierID    uuid.UUID `json:"supplier_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (GoodsReceiptBilledV1) Topic() string { return "purchase.goods_receipt_billed.v1" }

// OccurredAt returns the domain timestamp.
func (e GoodsReceiptBilledV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e GoodsReceiptBilledV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = GoodsReceiptBilledV1{}
	_              = register(GoodsReceiptBilledV1{})
)

// BillPostedV1 — a supplier bill was entered. Wire alias `purchase.bill_posted.v1`.
type BillPostedV1 struct {
	BillID        uuid.UUID `json:"bill_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	SupplierID    uuid.UUID `json:"supplier_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (BillPostedV1) Topic() string { return "purchase.bill_posted.v1" }

// OccurredAt returns the domain timestamp.
func (e BillPostedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e BillPostedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = BillPostedV1{}
	_              = register(BillPostedV1{})
)

// BillRevisedV1 — a held supplier bill was entered again. Wire alias `purchase.bill_revised.v1`.
type BillRevisedV1 struct {
	BillID        uuid.UUID `json:"bill_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	SupplierID    uuid.UUID `json:"supplier_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (BillRevisedV1) Topic() string { return "purchase.bill_revised.v1" }

// OccurredAt returns the domain timestamp.
func (e BillRevisedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e BillRevisedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = BillRevisedV1{}
	_              = register(BillRevisedV1{})
)

// BillVarianceAcceptedV1 — the variance of a supplier bill against its receipt was accepted. Wire alias `purchase.bill_variance_accepted.v1`.
type BillVarianceAcceptedV1 struct {
	BillID        uuid.UUID `json:"bill_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	SupplierID    uuid.UUID `json:"supplier_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (BillVarianceAcceptedV1) Topic() string { return "purchase.bill_variance_accepted.v1" }

// OccurredAt returns the domain timestamp.
func (e BillVarianceAcceptedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e BillVarianceAcceptedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = BillVarianceAcceptedV1{}
	_              = register(BillVarianceAcceptedV1{})
)

// BillPaidV1 — a supplier bill was paid in full. Wire alias `purchase.bill_paid.v1`.
type BillPaidV1 struct {
	BillID        uuid.UUID `json:"bill_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	SupplierID    uuid.UUID `json:"supplier_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (BillPaidV1) Topic() string { return "purchase.bill_paid.v1" }

// OccurredAt returns the domain timestamp.
func (e BillPaidV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e BillPaidV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = BillPaidV1{}
	_              = register(BillPaidV1{})
)

// BillDebitedV1 — a debit note was set against a supplier bill. Wire alias `purchase.bill_debited.v1`.
type BillDebitedV1 struct {
	BillID        uuid.UUID `json:"bill_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	SupplierID    uuid.UUID `json:"supplier_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (BillDebitedV1) Topic() string { return "purchase.bill_debited.v1" }

// OccurredAt returns the domain timestamp.
func (e BillDebitedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e BillDebitedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = BillDebitedV1{}
	_              = register(BillDebitedV1{})
)

// DebitNoteIssuedV1 — a debit note was issued. Wire alias `purchase.debit_note_issued.v1`.
type DebitNoteIssuedV1 struct {
	NoteID        uuid.UUID `json:"note_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	SupplierID    uuid.UUID `json:"supplier_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (DebitNoteIssuedV1) Topic() string { return "purchase.debit_note_issued.v1" }

// OccurredAt returns the domain timestamp.
func (e DebitNoteIssuedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e DebitNoteIssuedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = DebitNoteIssuedV1{}
	_              = register(DebitNoteIssuedV1{})
)

// CreditNoteRecordedV1 — the supplier's credit-note number was recorded on a debit note. Wire alias `purchase.credit_note_recorded.v1`.
type CreditNoteRecordedV1 struct {
	NoteID        uuid.UUID `json:"note_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	SupplierID    uuid.UUID `json:"supplier_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (CreditNoteRecordedV1) Topic() string { return "purchase.credit_note_recorded.v1" }

// OccurredAt returns the domain timestamp.
func (e CreditNoteRecordedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e CreditNoteRecordedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = CreditNoteRecordedV1{}
	_              = register(CreditNoteRecordedV1{})
)

// SupplierUpdatedV1 — a supplier's details were changed. Wire alias `purchase.supplier_updated.v1`.
type SupplierUpdatedV1 struct {
	SupplierID    uuid.UUID `json:"supplier_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (SupplierUpdatedV1) Topic() string { return "purchase.supplier_updated.v1" }

// OccurredAt returns the domain timestamp.
func (e SupplierUpdatedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e SupplierUpdatedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = SupplierUpdatedV1{}
	_              = register(SupplierUpdatedV1{})
)

// SupplierDeactivatedV1 — a supplier was made inactive. Wire alias `purchase.supplier_deactivated.v1`.
type SupplierDeactivatedV1 struct {
	SupplierID    uuid.UUID `json:"supplier_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (SupplierDeactivatedV1) Topic() string { return "purchase.supplier_deactivated.v1" }

// OccurredAt returns the domain timestamp.
func (e SupplierDeactivatedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e SupplierDeactivatedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = SupplierDeactivatedV1{}
	_              = register(SupplierDeactivatedV1{})
)

// SupplierReactivatedV1 — an inactive supplier was made active again. Wire alias `purchase.supplier_reactivated.v1`.
type SupplierReactivatedV1 struct {
	SupplierID    uuid.UUID `json:"supplier_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (SupplierReactivatedV1) Topic() string { return "purchase.supplier_reactivated.v1" }

// OccurredAt returns the domain timestamp.
func (e SupplierReactivatedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e SupplierReactivatedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = SupplierReactivatedV1{}
	_              = register(SupplierReactivatedV1{})
)

// MaterialRegisteredV1 — a packing material was registered. Wire alias `purchase.material_registered.v1`.
type MaterialRegisteredV1 struct {
	MaterialID    uuid.UUID `json:"material_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (MaterialRegisteredV1) Topic() string { return "purchase.material_registered.v1" }

// OccurredAt returns the domain timestamp.
func (e MaterialRegisteredV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e MaterialRegisteredV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = MaterialRegisteredV1{}
	_              = register(MaterialRegisteredV1{})
)

// MaterialUpdatedV1 — a packing material's details were changed. Wire alias `purchase.material_updated.v1`.
type MaterialUpdatedV1 struct {
	MaterialID    uuid.UUID `json:"material_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (MaterialUpdatedV1) Topic() string { return "purchase.material_updated.v1" }

// OccurredAt returns the domain timestamp.
func (e MaterialUpdatedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e MaterialUpdatedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = MaterialUpdatedV1{}
	_              = register(MaterialUpdatedV1{})
)

// MaterialDeactivatedV1 — a packing material was made inactive. Wire alias `purchase.material_deactivated.v1`.
type MaterialDeactivatedV1 struct {
	MaterialID    uuid.UUID `json:"material_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (MaterialDeactivatedV1) Topic() string { return "purchase.material_deactivated.v1" }

// OccurredAt returns the domain timestamp.
func (e MaterialDeactivatedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e MaterialDeactivatedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = MaterialDeactivatedV1{}
	_              = register(MaterialDeactivatedV1{})
)

// MaterialReactivatedV1 — an inactive packing material was made active again. Wire alias `purchase.material_reactivated.v1`.
type MaterialReactivatedV1 struct {
	MaterialID    uuid.UUID `json:"material_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (MaterialReactivatedV1) Topic() string { return "purchase.material_reactivated.v1" }

// OccurredAt returns the domain timestamp.
func (e MaterialReactivatedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e MaterialReactivatedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = MaterialReactivatedV1{}
	_              = register(MaterialReactivatedV1{})
)

// MaterialStockMovedV1 — a packing material's stock moved. Wire alias `purchase.material_stock_moved.v1`.
type MaterialStockMovedV1 struct {
	MaterialID    uuid.UUID `json:"material_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (MaterialStockMovedV1) Topic() string { return "purchase.material_stock_moved.v1" }

// OccurredAt returns the domain timestamp.
func (e MaterialStockMovedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e MaterialStockMovedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = MaterialStockMovedV1{}
	_              = register(MaterialStockMovedV1{})
)

// JobWorkSentV1 — material was sent to a job worker. Wire alias `purchase.job_work_sent.v1`.
type JobWorkSentV1 struct {
	ChallanID     uuid.UUID `json:"challan_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	JobWorkerID   uuid.UUID `json:"job_worker_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (JobWorkSentV1) Topic() string { return "purchase.job_work_sent.v1" }

// OccurredAt returns the domain timestamp.
func (e JobWorkSentV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e JobWorkSentV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = JobWorkSentV1{}
	_              = register(JobWorkSentV1{})
)

// JobWorkReceivedV1 — a job worker's receipt came back. Wire alias `purchase.job_work_received.v1`.
type JobWorkReceivedV1 struct {
	ChallanID     uuid.UUID `json:"challan_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	JobWorkerID   uuid.UUID `json:"job_worker_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (JobWorkReceivedV1) Topic() string { return "purchase.job_work_received.v1" }

// OccurredAt returns the domain timestamp.
func (e JobWorkReceivedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e JobWorkReceivedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = JobWorkReceivedV1{}
	_              = register(JobWorkReceivedV1{})
)

// JobWorkCancelledV1 — a job-work challan was cancelled. Wire alias `purchase.job_work_cancelled.v1`.
type JobWorkCancelledV1 struct {
	ChallanID     uuid.UUID `json:"challan_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	JobWorkerID   uuid.UUID `json:"job_worker_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (JobWorkCancelledV1) Topic() string { return "purchase.job_work_cancelled.v1" }

// OccurredAt returns the domain timestamp.
func (e JobWorkCancelledV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e JobWorkCancelledV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = JobWorkCancelledV1{}
	_              = register(JobWorkCancelledV1{})
)

// JobWorkReceiptCancelledV1 — a job worker's receipt was cancelled. Wire alias `purchase.job_work_receipt_cancelled.v1`.
type JobWorkReceiptCancelledV1 struct {
	ChallanID     uuid.UUID `json:"challan_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	JobWorkerID   uuid.UUID `json:"job_worker_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (JobWorkReceiptCancelledV1) Topic() string { return "purchase.job_work_receipt_cancelled.v1" }

// OccurredAt returns the domain timestamp.
func (e JobWorkReceiptCancelledV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e JobWorkReceiptCancelledV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = JobWorkReceiptCancelledV1{}
	_              = register(JobWorkReceiptCancelledV1{})
)

// SupplierPaidV1 — a supplier payment was recorded. Wire alias `purchase.supplier_paid.v1`.
type SupplierPaidV1 struct {
	PaymentID     uuid.UUID `json:"payment_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	SupplierID    uuid.UUID `json:"supplier_id"`
	AmountPaise   int64     `json:"amount_paise"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (SupplierPaidV1) Topic() string { return "purchase.supplier_paid.v1" }

// OccurredAt returns the domain timestamp.
func (e SupplierPaidV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e SupplierPaidV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var _ = register(SupplierPaidV1{})

var _ TenantScoped = SupplierPaidV1{}

// PaymentCancelledV1 — a payment entered by mistake was cancelled: it keeps its number, and its money
// (AmountPaise) no longer counts (apply-credit spec 2026-12-14). Wire alias `purchase.payment_cancelled.v1`.
type PaymentCancelledV1 struct {
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	PaymentID     uuid.UUID `json:"payment_id"`
	SupplierID    uuid.UUID `json:"supplier_id"`
	AmountPaise   int64     `json:"amount_paise"`
	Reason        string    `json:"reason"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (PaymentCancelledV1) Topic() string { return "purchase.payment_cancelled.v1" }

// OccurredAt returns the domain timestamp.
func (e PaymentCancelledV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e PaymentCancelledV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = PaymentCancelledV1{}
	_              = register(PaymentCancelledV1{})
)

// CreditAppliedItem is one application of a [CreditAppliedV1]: an amount set against one target (TargetKind
// `bill` or `opening`).
type CreditAppliedItem struct {
	ApplicationID uuid.UUID `json:"application_id"`
	TargetKind    string    `json:"target_kind"`
	TargetID      uuid.UUID `json:"target_id"`
	AmountPaise   int64     `json:"amount_paise"`
}

// CreditAppliedV1 — credit one source of a supplier held was set against what the company owed that supplier
// (apply-credit spec 2026-12-14): SourceKind `payment` (money on account), `opening` (an opening credit) or
// `debit_note` (an issued note that names no bill); one event per write, its applications as Items in the
// order the write named them. Wire alias `purchase.credit_applied.v1`.
type CreditAppliedV1 struct {
	TenantIDClaim uuid.UUID           `json:"tenant_id"`
	SupplierID    uuid.UUID           `json:"supplier_id"`
	SourceKind    string              `json:"source_kind"`
	SourceID      uuid.UUID           `json:"source_id"`
	Items         []CreditAppliedItem `json:"items"`
	OccurredAtUTC time.Time           `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (CreditAppliedV1) Topic() string { return "purchase.credit_applied.v1" }

// OccurredAt returns the domain timestamp.
func (e CreditAppliedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e CreditAppliedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = CreditAppliedV1{}
	_              = register(CreditAppliedV1{})
)

// CreditApplicationReversedV1 — an application of credit was undone (apply-credit spec 2026-12-14): its
// amount went back to the source and onto the target again. ReversalID is the entry that undid
// ApplicationID; Reason is why. Wire alias `purchase.credit_application_reversed.v1`.
type CreditApplicationReversedV1 struct {
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	SupplierID    uuid.UUID `json:"supplier_id"`
	ApplicationID uuid.UUID `json:"application_id"`
	ReversalID    uuid.UUID `json:"reversal_id"`
	SourceKind    string    `json:"source_kind"`
	SourceID      uuid.UUID `json:"source_id"`
	TargetKind    string    `json:"target_kind"`
	TargetID      uuid.UUID `json:"target_id"`
	AmountPaise   int64     `json:"amount_paise"`
	Reason        string    `json:"reason"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (CreditApplicationReversedV1) Topic() string { return "purchase.credit_application_reversed.v1" }

// OccurredAt returns the domain timestamp.
func (e CreditApplicationReversedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e CreditApplicationReversedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = CreditApplicationReversedV1{}
	_              = register(CreditApplicationReversedV1{})
)

// BillPaymentReversedV1 — an amount a payment or an opening credit had settled on a bill was put back on its
// outstanding: the bill's own fact when an application is reversed (ADR 0083), never purchase.bill_paid.v1.
// Wire alias `purchase.bill_payment_reversed.v1`.
type BillPaymentReversedV1 struct {
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	BillID        uuid.UUID `json:"bill_id"`
	SupplierID    uuid.UUID `json:"supplier_id"`
	AmountPaise   int64     `json:"amount_paise"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (BillPaymentReversedV1) Topic() string { return "purchase.bill_payment_reversed.v1" }

// OccurredAt returns the domain timestamp.
func (e BillPaymentReversedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e BillPaymentReversedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = BillPaymentReversedV1{}
	_              = register(BillPaymentReversedV1{})
)

// OrderOverdueV1 — the daily scan: a placed or part-received purchase order is past its expected date
// (at most once a day per order). Wire alias `purchase.order_overdue.v1`.
type OrderOverdueV1 struct {
	OrderID       uuid.UUID `json:"order_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	SupplierID    uuid.UUID `json:"supplier_id"`
	SupplierName  string    `json:"supplier_name"`
	Number        string    `json:"number"`
	ExpectedOn    time.Time `json:"expected_on"`
	DaysLate      int       `json:"days_late"`
	OccurredAtUTC time.Time `json:"occurred_at"`
}

// Topic returns the wire topic.
func (OrderOverdueV1) Topic() string { return "purchase.order_overdue.v1" }

// OccurredAt returns the domain timestamp.
func (e OrderOverdueV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e OrderOverdueV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// The kinds of a payable in [BillDueV1]: a purchase bill, or an opening payable from the old books.
const (
	PayableBill        = "bill"
	PayableOpeningBill = "opening_bill"
)

// BillDueV1 — the daily scan: a bill with money owed falls due within the window or is overdue (at most
// once a day per bill). Wire alias `purchase.bill_due.v1`. Kind `bill` names a purchase bill (bill_id,
// number); `opening_bill` an opening payable from the old books (opening_payable_id, no number, its old
// number as invoice_no; preflight M4). An opening without a number carries its kind (opening_kind: `bill`,
// a bill imported without its number, or `difference`) and a bill its date (bill_date), so the alert names
// it; supplier_on_account_paise is what stands to the company's credit with the supplier, not yet applied:
// exactly the supplier balance's on_account_paise (unapplied payment advances, opening advances and
// on-account payments, debit notes that lowered no bill; review N-1), which the alert names as credit
// with the supplier not yet applied (lane OA round 1; all three additive, absent when zero).
type BillDueV1 struct {
	Kind                   string    `json:"kind"`
	BillID                 uuid.UUID `json:"bill_id,omitzero"`
	OpeningPayableID       uuid.UUID `json:"opening_payable_id,omitzero"`
	TenantIDClaim          uuid.UUID `json:"tenant_id"`
	SupplierID             uuid.UUID `json:"supplier_id"`
	SupplierName           string    `json:"supplier_name"`
	Number                 string    `json:"number,omitzero"`
	InvoiceNo              string    `json:"invoice_no"`
	DueOn                  time.Time `json:"due_on"`
	DaysPastDue            int       `json:"days_past_due"` // negative = due in that many days
	OutstandingPaise       int64     `json:"outstanding_paise"`
	OccurredAtUTC          time.Time `json:"occurred_at"`
	OpeningKind            string    `json:"opening_kind,omitzero"`
	BillDate               time.Time `json:"bill_date,omitzero"`
	SupplierOnAccountPaise int64     `json:"supplier_on_account_paise,omitzero"`
}

// Topic returns the wire topic.
func (BillDueV1) Topic() string { return "purchase.bill_due.v1" }

// OccurredAt returns the domain timestamp.
func (e BillDueV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e BillDueV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_              = register(OrderOverdueV1{})
	_              = register(BillDueV1{})
	_ TenantScoped = OrderOverdueV1{}
	_ TenantScoped = BillDueV1{}
)

// JobWorkReturnDueV1 is raised by the daily scan when a job-work challan's inputs are due back within 30
// days, and once more (Overdue) when the date arrives.
type JobWorkReturnDueV1 struct {
	ChallanID     uuid.UUID `json:"challan_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	JobWorkerID   uuid.UUID `json:"job_worker_id"`
	JobWorkerName string    `json:"job_worker_name"`
	Number        string    `json:"number"`
	ReturnDueOn   time.Time `json:"return_due_on"`
	Overdue       bool      `json:"overdue"`
	OccurredAtUTC time.Time `json:"occurred_at"`
}

// Topic returns the wire topic.
func (JobWorkReturnDueV1) Topic() string { return "purchase.job_work_return_due.v1" }

// OccurredAt returns the domain timestamp.
func (e JobWorkReturnDueV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e JobWorkReturnDueV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_              = register(JobWorkReturnDueV1{})
	_ TenantScoped = JobWorkReturnDueV1{}
)
