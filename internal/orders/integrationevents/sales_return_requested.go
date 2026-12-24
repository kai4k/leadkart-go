package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// SalesReturnRequestedV1 asks the stock module to take back the goods a credit note returns, in the transaction that
// wrote the note. Orders has already judged the batches and quantities, so the stock module cannot refuse it and
// answers nothing; the credit note id is the idempotency key. TenantScoped.
type SalesReturnRequestedV1 struct {
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	CreditNoteID  string    `json:"credit_note_id"`
	Number        string    `json:"number"`
	// OrderID is empty for goods returned against an opening bill.
	OrderID                 string            `json:"order_id,omitzero"`
	Lines                   []SalesReturnLine `json:"lines"`
	RequestedByMembershipID string            `json:"requested_by_membership_id"`
	OccurredAtUTC           time.Time         `json:"occurred_at_utc"`
}

// SalesReturnLine is units of one batch that came back.
type SalesReturnLine struct {
	ProductID string `json:"product_id"`
	BatchID   string `json:"batch_id"`
	Qty       int64  `json:"qty"`
	// Condition is saleable, expired or damaged.
	Condition string `json:"condition"`
}

// TopicSalesReturnRequestedV1 is the canonical wire alias.
const TopicSalesReturnRequestedV1 = "orders.sales_return_requested.v1"

// Topic returns the canonical wire alias.
func (SalesReturnRequestedV1) Topic() string { return TopicSalesReturnRequestedV1 }

// OccurredAt returns the domain timestamp.
func (e SalesReturnRequestedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e SalesReturnRequestedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = SalesReturnRequestedV1{}
	_              = register(SalesReturnRequestedV1{})
)
