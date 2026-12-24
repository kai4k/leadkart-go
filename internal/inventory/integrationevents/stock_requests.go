// Inventory's answers to the saga requests (design X4E §2 to §4): the pivot step runs all-or-nothing in one
// Inventory transaction, is never compensated, and is answered by one of these.
package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// OrderStockShippedV1 — an order's hold was shipped for an attempt: the units left their batches. Wire alias `inventory.order_stock_shipped.v1`. Tenant-scoped.
type OrderStockShippedV1 struct {
	OrderID             uuid.UUID `json:"order_id"`
	AttemptID           uuid.UUID `json:"attempt_id"`
	BatchCount          int       `json:"batch_count"`
	ShippedByMembership uuid.UUID `json:"shipped_by_membership"`
	TenantIDClaim       uuid.UUID `json:"tenant_id"`
	OccurredAtUTC       time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (OrderStockShippedV1) Topic() string { return "inventory.order_stock_shipped.v1" }

// OccurredAt returns the domain timestamp.
func (e OrderStockShippedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e OrderStockShippedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = OrderStockShippedV1{}
	_              = register(OrderStockShippedV1{})
)

// OrderStockShipRefusedV1 — the order's stock was not shipped for an attempt, and nothing moved. Reason is order_stock_not_held, order_stock_mismatch or order_stock_expired; ProductID and BatchID name what it found. Wire alias `inventory.order_stock_ship_refused.v1`. Tenant-scoped.
type OrderStockShipRefusedV1 struct {
	OrderID       uuid.UUID `json:"order_id"`
	AttemptID     uuid.UUID `json:"attempt_id"`
	Reason        string    `json:"reason"`
	ProductID     uuid.UUID `json:"product_id,omitzero"`
	BatchID       uuid.UUID `json:"batch_id,omitzero"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (OrderStockShipRefusedV1) Topic() string { return "inventory.order_stock_ship_refused.v1" }

// OccurredAt returns the domain timestamp.
func (e OrderStockShipRefusedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e OrderStockShipRefusedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = OrderStockShipRefusedV1{}
	_              = register(OrderStockShipRefusedV1{})
)

// ReceivedLine is the batch one line of a goods receipt took its stock into; Created is true when the batch was new.
type ReceivedLine struct {
	LineNo  int       `json:"line_no"`
	BatchID uuid.UUID `json:"batch_id"`
	Created bool      `json:"created"`
}

// PurchasedStockReceivedV1 — every product line of a goods receipt came in, in one transaction. Warnings are non-fatal conditions (past the sellable cut-off). Wire alias `inventory.purchased_stock_received.v1`. Tenant-scoped.
type PurchasedStockReceivedV1 struct {
	ReceiptID     uuid.UUID      `json:"receipt_id"`
	Lines         []ReceivedLine `json:"lines"`
	Warnings      []string       `json:"warnings"`
	TenantIDClaim uuid.UUID      `json:"tenant_id"`
	OccurredAtUTC time.Time      `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (PurchasedStockReceivedV1) Topic() string { return "inventory.purchased_stock_received.v1" }

// OccurredAt returns the domain timestamp.
func (e PurchasedStockReceivedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e PurchasedStockReceivedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = PurchasedStockReceivedV1{}
	_              = register(PurchasedStockReceivedV1{})
)

// PurchasedStockRefusedV1 — a goods receipt's stock did not come in and nothing moved. Reason is product_not_found, product_inactive, batch_mismatch, batch_expired or invalid_batch; LineNo is the line it refused, Field and FieldCode the printed field a maker or date refusal names. Wire alias `inventory.purchased_stock_refused.v1`. Tenant-scoped.
type PurchasedStockRefusedV1 struct {
	ReceiptID     uuid.UUID `json:"receipt_id"`
	Reason        string    `json:"reason"`
	LineNo        int       `json:"line_no"`
	Field         string    `json:"field,omitzero"`
	FieldCode     string    `json:"field_code,omitzero"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (PurchasedStockRefusedV1) Topic() string { return "inventory.purchased_stock_refused.v1" }

// OccurredAt returns the domain timestamp.
func (e PurchasedStockRefusedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e PurchasedStockRefusedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = PurchasedStockRefusedV1{}
	_              = register(PurchasedStockRefusedV1{})
)

// StockReturnedToMakerV1 — a debit note's quarantined units went back to the maker, every batch in one transaction. Wire alias `inventory.stock_returned_to_maker.v1`. Tenant-scoped.
type StockReturnedToMakerV1 struct {
	NoteID        uuid.UUID `json:"note_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (StockReturnedToMakerV1) Topic() string { return "inventory.stock_returned_to_maker.v1" }

// OccurredAt returns the domain timestamp.
func (e StockReturnedToMakerV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e StockReturnedToMakerV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = StockReturnedToMakerV1{}
	_              = register(StockReturnedToMakerV1{})
)

// StockReturnRefusedV1 — a debit note's return did not happen and nothing moved. Reason is batch_not_found or not_quarantined; BatchID is the batch it refused. Wire alias `inventory.stock_return_refused.v1`. Tenant-scoped.
type StockReturnRefusedV1 struct {
	NoteID        uuid.UUID `json:"note_id"`
	Reason        string    `json:"reason"`
	BatchID       uuid.UUID `json:"batch_id,omitzero"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (StockReturnRefusedV1) Topic() string { return "inventory.stock_return_refused.v1" }

// OccurredAt returns the domain timestamp.
func (e StockReturnRefusedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e StockReturnRefusedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = StockReturnRefusedV1{}
	_              = register(StockReturnRefusedV1{})
)

// PurchasedStockReversedV1 — the units of a cancelled goods receipt left their batches. RequestID is the cancel attempt. Wire alias `inventory.purchased_stock_reversed.v1`. Tenant-scoped.
type PurchasedStockReversedV1 struct {
	RequestID     uuid.UUID `json:"request_id"`
	ReceiptID     uuid.UUID `json:"receipt_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (PurchasedStockReversedV1) Topic() string { return "inventory.purchased_stock_reversed.v1" }

// OccurredAt returns the domain timestamp.
func (e PurchasedStockReversedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e PurchasedStockReversedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = PurchasedStockReversedV1{}
	_              = register(PurchasedStockReversedV1{})
)

// PurchaseReversalRefusedV1 — nothing left: a batch is gone (batch_not_found) or holds fewer free units than the receipt brought (stock_moved, with the batch number and how many are missing). Wire alias `inventory.purchase_reversal_refused.v1`. Tenant-scoped.
type PurchaseReversalRefusedV1 struct {
	RequestID     uuid.UUID `json:"request_id"`
	ReceiptID     uuid.UUID `json:"receipt_id"`
	Reason        string    `json:"reason"`
	BatchID       uuid.UUID `json:"batch_id,omitzero"`
	BatchNumber   string    `json:"batch_number,omitzero"`
	ShortQty      int64     `json:"short_qty,omitzero"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (PurchaseReversalRefusedV1) Topic() string { return "inventory.purchase_reversal_refused.v1" }

// OccurredAt returns the domain timestamp.
func (e PurchaseReversalRefusedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e PurchaseReversalRefusedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = PurchaseReversalRefusedV1{}
	_              = register(PurchaseReversalRefusedV1{})
)
