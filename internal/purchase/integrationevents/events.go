package integrationevents

import (
	"time"

	"github.com/google/uuid"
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

var _ = register(PurchaseOrderPlacedV1{})

// PurchaseOrderChangedV1 — any other change of a purchase order (created, edited, received,
// short_closed, cancelled). Wire alias `purchase.purchase_order_changed.v1`.
type PurchaseOrderChangedV1 struct {
	OrderID       uuid.UUID `json:"order_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	SupplierID    uuid.UUID `json:"supplier_id"`
	Action        string    `json:"action"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (PurchaseOrderChangedV1) Topic() string { return "purchase.purchase_order_changed.v1" }

// OccurredAt returns the domain timestamp.
func (e PurchaseOrderChangedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e PurchaseOrderChangedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var _ = register(PurchaseOrderChangedV1{})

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

var _ = register(GoodsReceivedV1{})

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

var _ = register(GoodsReceiptBilledV1{})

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

var _ = register(BillPostedV1{})

// BillChangedV1 — any other change of a bill (variance_accepted, paid, debited). Wire alias
// `purchase.bill_changed.v1`.
type BillChangedV1 struct {
	BillID        uuid.UUID `json:"bill_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	SupplierID    uuid.UUID `json:"supplier_id"`
	Action        string    `json:"action"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (BillChangedV1) Topic() string { return "purchase.bill_changed.v1" }

// OccurredAt returns the domain timestamp.
func (e BillChangedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e BillChangedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var _ = register(BillChangedV1{})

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

// PaymentChangedV1 — any later change of a supplier payment (advance_applied: money held on account set
// against a bill). Wire alias `purchase.payment_changed.v1`.
type PaymentChangedV1 struct {
	PaymentID     uuid.UUID `json:"payment_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	SupplierID    uuid.UUID `json:"supplier_id"`
	Action        string    `json:"action"`
	AmountPaise   int64     `json:"amount_paise"`
	OccurredAtUTC time.Time `json:"occurred_at"`
}

// Topic returns the wire topic.
func (PaymentChangedV1) Topic() string { return "purchase.payment_changed.v1" }

// OccurredAt returns the domain timestamp.
func (e PaymentChangedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e PaymentChangedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_              = register(PaymentChangedV1{})
	_ TenantScoped = PaymentChangedV1{}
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
// number as invoice_no; preflight M4).
type BillDueV1 struct {
	Kind             string    `json:"kind"`
	BillID           uuid.UUID `json:"bill_id,omitzero"`
	OpeningPayableID uuid.UUID `json:"opening_payable_id,omitzero"`
	TenantIDClaim    uuid.UUID `json:"tenant_id"`
	SupplierID       uuid.UUID `json:"supplier_id"`
	SupplierName     string    `json:"supplier_name"`
	Number           string    `json:"number,omitzero"`
	InvoiceNo        string    `json:"invoice_no"`
	DueOn            time.Time `json:"due_on"`
	DaysPastDue      int       `json:"days_past_due"` // negative = due in that many days
	OutstandingPaise int64     `json:"outstanding_paise"`
	OccurredAtUTC    time.Time `json:"occurred_at"`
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

var _ = register(DebitNoteIssuedV1{})

// DebitNoteChangedV1 — the supplier's credit-note number was recorded. Wire alias
// `purchase.debit_note_changed.v1`.
type DebitNoteChangedV1 struct {
	NoteID        uuid.UUID `json:"note_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	SupplierID    uuid.UUID `json:"supplier_id"`
	Action        string    `json:"action"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (DebitNoteChangedV1) Topic() string { return "purchase.debit_note_changed.v1" }

// OccurredAt returns the domain timestamp.
func (e DebitNoteChangedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e DebitNoteChangedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var _ = register(DebitNoteChangedV1{})

// SupplierChangedV1 — a supplier was created, updated, deactivated or reactivated. Wire alias
// `purchase.supplier_changed.v1`.
type SupplierChangedV1 struct {
	SupplierID    uuid.UUID `json:"supplier_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	Action        string    `json:"action"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (SupplierChangedV1) Topic() string { return "purchase.supplier_changed.v1" }

// OccurredAt returns the domain timestamp.
func (e SupplierChangedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e SupplierChangedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var _ = register(SupplierChangedV1{})

// MaterialChangedV1 — a packing material was created, updated, switched or moved. Wire alias
// `purchase.material_changed.v1`.
type MaterialChangedV1 struct {
	MaterialID    uuid.UUID `json:"material_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	Action        string    `json:"action"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (MaterialChangedV1) Topic() string { return "purchase.material_changed.v1" }

// OccurredAt returns the domain timestamp.
func (e MaterialChangedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e MaterialChangedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var _ = register(MaterialChangedV1{})

// JobWorkChangedV1 — material was sent to a job worker, or a receipt came back. Wire alias
// `purchase.job_work_changed.v1`.
type JobWorkChangedV1 struct {
	ChallanID     uuid.UUID `json:"challan_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	JobWorkerID   uuid.UUID `json:"job_worker_id"`
	Action        string    `json:"action"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (JobWorkChangedV1) Topic() string { return "purchase.job_work_changed.v1" }

// OccurredAt returns the domain timestamp.
func (e JobWorkChangedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e JobWorkChangedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var _ = register(JobWorkChangedV1{})

// Every Purchase event belongs to one company: the compile-time scope assertions the routing and the
// audit enrichment rely on.
var _ TenantScoped = PurchaseOrderPlacedV1{}
var _ TenantScoped = PurchaseOrderChangedV1{}
var _ TenantScoped = GoodsReceivedV1{}
var _ TenantScoped = GoodsReceiptBilledV1{}
var _ TenantScoped = BillPostedV1{}
var _ TenantScoped = BillChangedV1{}
var _ TenantScoped = SupplierPaidV1{}
var _ TenantScoped = DebitNoteIssuedV1{}
var _ TenantScoped = DebitNoteChangedV1{}
var _ TenantScoped = SupplierChangedV1{}
var _ TenantScoped = MaterialChangedV1{}
var _ TenantScoped = JobWorkChangedV1{}
