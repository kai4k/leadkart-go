// Purchase's side of the goods-receipt and debit-note sagas (design X4E §3, §4): the recorded documents that ask
// Inventory for the stock, their failures, and the reversals of the locks they took (the purchase order's
// quantities, the bill's outstanding).
package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// RecordedReceiptLine is one product line of a recorded goods receipt, as Inventory takes it in: the batch it
// names (found or created), the printed maker resolved at post, and what the units cost. Material lines are not here.
type RecordedReceiptLine struct {
	LineNo                     int       `json:"line_no"`
	ProductID                  uuid.UUID `json:"product_id"`
	BatchNumber                string    `json:"batch_number"`
	ManufactureDate            time.Time `json:"manufacture_date,omitzero"`
	ExpiryDate                 time.Time `json:"expiry_date"`
	ManufacturerName           string    `json:"manufacturer_name"`
	ManufacturingLicenceNumber string    `json:"manufacturing_licence_number"`
	MRPPaise                   int64     `json:"mrp_paise"`
	LandedRatePaise            int64     `json:"landed_rate_paise"`
	Quantity                   int64     `json:"quantity"`
}

// GoodsReceiptRecordedV1 — a goods receipt was posted Pending; Inventory takes its product lines in. Number is the receipt's number, the movements' reference. Wire alias `purchase.goods_receipt_recorded.v1`. Tenant-scoped.
type GoodsReceiptRecordedV1 struct {
	ReceiptID            uuid.UUID             `json:"receipt_id"`
	Number               string                `json:"number"`
	SupplierID           uuid.UUID             `json:"supplier_id"`
	Lines                []RecordedReceiptLine `json:"lines"`
	RecordedByMembership uuid.UUID             `json:"recorded_by_membership"`
	TenantIDClaim        uuid.UUID             `json:"tenant_id"`
	OccurredAtUTC        time.Time             `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (GoodsReceiptRecordedV1) Topic() string { return "purchase.goods_receipt_recorded.v1" }

// OccurredAt returns the domain timestamp.
func (e GoodsReceiptRecordedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e GoodsReceiptRecordedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = GoodsReceiptRecordedV1{}
	_              = register(GoodsReceiptRecordedV1{})
)

// GoodsReceiptFailedV1 — a Pending goods receipt failed: Inventory refused and nothing came in. The receipt keeps its number and is final. Reason is Inventory's code. Wire alias `purchase.goods_receipt_failed.v1`. Tenant-scoped.
type GoodsReceiptFailedV1 struct {
	ReceiptID             uuid.UUID `json:"receipt_id"`
	Number                string    `json:"number"`
	Reason                string    `json:"reason"`
	LineNo                int       `json:"line_no"`
	Field                 string    `json:"field,omitzero"`
	FieldCode             string    `json:"field_code,omitzero"`
	RequestedByMembership uuid.UUID `json:"requested_by_membership"`
	TenantIDClaim         uuid.UUID `json:"tenant_id"`
	OccurredAtUTC         time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (GoodsReceiptFailedV1) Topic() string { return "purchase.goods_receipt_failed.v1" }

// OccurredAt returns the domain timestamp.
func (e GoodsReceiptFailedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e GoodsReceiptFailedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = GoodsReceiptFailedV1{}
	_              = register(GoodsReceiptFailedV1{})
)

// RecordedReturn is the units a debit note sends back from one batch, summed per batch.
type RecordedReturn struct {
	BatchID  uuid.UUID `json:"batch_id"`
	Quantity int64     `json:"quantity"`
}

// DebitNoteRecordedV1 — a goods-return debit note was issued Pending; Inventory sends the quarantined units back. Wire alias `purchase.debit_note_recorded.v1`. Tenant-scoped.
type DebitNoteRecordedV1 struct {
	NoteID               uuid.UUID        `json:"note_id"`
	Number               string           `json:"number"`
	SupplierID           uuid.UUID        `json:"supplier_id"`
	Returns              []RecordedReturn `json:"returns"`
	RecordedByMembership uuid.UUID        `json:"recorded_by_membership"`
	TenantIDClaim        uuid.UUID        `json:"tenant_id"`
	OccurredAtUTC        time.Time        `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (DebitNoteRecordedV1) Topic() string { return "purchase.debit_note_recorded.v1" }

// OccurredAt returns the domain timestamp.
func (e DebitNoteRecordedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e DebitNoteRecordedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = DebitNoteRecordedV1{}
	_              = register(DebitNoteRecordedV1{})
)

// DebitNoteCancelledV1 — an issued debit note was cancelled. Returns are the units of a goods return, which
// Inventory takes back into quarantine; empty for a note that moved no goods. Wire alias `purchase.debit_note_cancelled.v1`. Tenant-scoped.
type DebitNoteCancelledV1 struct {
	NoteID                uuid.UUID        `json:"note_id"`
	Number                string           `json:"number"`
	SupplierID            uuid.UUID        `json:"supplier_id"`
	Returns               []RecordedReturn `json:"returns"`
	CancelledByMembership uuid.UUID        `json:"cancelled_by_membership"`
	TenantIDClaim         uuid.UUID        `json:"tenant_id"`
	OccurredAtUTC         time.Time        `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (DebitNoteCancelledV1) Topic() string { return "purchase.debit_note_cancelled.v1" }

// OccurredAt returns the domain timestamp.
func (e DebitNoteCancelledV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e DebitNoteCancelledV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = DebitNoteCancelledV1{}
	_              = register(DebitNoteCancelledV1{})
)

// DebitNoteFailedV1 — a Pending debit note failed: Inventory refused and nothing was sent back. The note keeps its number and is final. Reason is Inventory's code; BatchID the batch it refused. Wire alias `purchase.debit_note_failed.v1`. Tenant-scoped.
type DebitNoteFailedV1 struct {
	NoteID                uuid.UUID `json:"note_id"`
	Number                string    `json:"number"`
	Reason                string    `json:"reason"`
	BatchID               uuid.UUID `json:"batch_id,omitzero"`
	RequestedByMembership uuid.UUID `json:"requested_by_membership"`
	TenantIDClaim         uuid.UUID `json:"tenant_id"`
	OccurredAtUTC         time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (DebitNoteFailedV1) Topic() string { return "purchase.debit_note_failed.v1" }

// OccurredAt returns the domain timestamp.
func (e DebitNoteFailedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e DebitNoteFailedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = DebitNoteFailedV1{}
	_              = register(DebitNoteFailedV1{})
)

// POReceiptReversedV1 — a failed receipt's quantities were taken off its purchase order again (the compensation of the over-receipt lock). Wire alias `purchase.po_receipt_reversed.v1`. Tenant-scoped.
type POReceiptReversedV1 struct {
	OrderID       uuid.UUID `json:"order_id"`
	ReceiptID     uuid.UUID `json:"receipt_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (POReceiptReversedV1) Topic() string { return "purchase.po_receipt_reversed.v1" }

// OccurredAt returns the domain timestamp.
func (e POReceiptReversedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e POReceiptReversedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = POReceiptReversedV1{}
	_              = register(POReceiptReversedV1{})
)

// BillDebitReversedV1 — a debit put back on a bill (failed note or undone application): a debit note's amount
// went back onto the bill's outstanding, either because the note failed (the compensation of the debit lock) or
// because the application of a bill-less note's credit to the bill was reversed (apply-credit spec 2026-12-14;
// that undoing is also purchase.credit_application_reversed.v1). NoteID is the note either way. Wire alias
// `purchase.bill_debit_reversed.v1`. Tenant-scoped.
type BillDebitReversedV1 struct {
	BillID        uuid.UUID `json:"bill_id"`
	NoteID        uuid.UUID `json:"note_id"`
	AmountPaise   int64     `json:"amount_paise"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (BillDebitReversedV1) Topic() string { return "purchase.bill_debit_reversed.v1" }

// OccurredAt returns the domain timestamp.
func (e BillDebitReversedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e BillDebitReversedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = BillDebitReversedV1{}
	_              = register(BillDebitReversedV1{})
)

// The kinds of request a [StockRequestAbandonedV1] names; Inventory's ledger spells them the same way.
const (
	AbandonedPurchaseReceipt  = "purchase_receipt"
	AbandonedMakerReturn      = "maker_return"
	AbandonedPurchaseReversal = "purchase_reversal"
)

// StockRequestAbandonedV1 — a member gave up waiting for Inventory's answer: Inventory refuses the request if it
// has not decided it, and repeats its answer if it has. RequestID and SourceID are the request's own. Wire alias
// `purchase.stock_request_abandoned.v1`. Tenant-scoped.
type StockRequestAbandonedV1 struct {
	RequestID             uuid.UUID `json:"request_id"`
	Kind                  string    `json:"kind"`
	SourceID              uuid.UUID `json:"source_id"`
	AbandonedByMembership uuid.UUID `json:"abandoned_by_membership"`
	TenantIDClaim         uuid.UUID `json:"tenant_id"`
	OccurredAtUTC         time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (StockRequestAbandonedV1) Topic() string { return "purchase.stock_request_abandoned.v1" }

// OccurredAt returns the domain timestamp.
func (e StockRequestAbandonedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e StockRequestAbandonedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = StockRequestAbandonedV1{}
	_              = register(StockRequestAbandonedV1{})
)
