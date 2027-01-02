package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// SalesReturnReversalRequestedV1 asks the stock module to take out again the goods a credit note brought back,
// so the note can be reversed. The stock may have moved on, so it answers. RequestID is the idempotency key: one per
// attempt. TenantScoped.
type SalesReturnReversalRequestedV1 struct {
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	RequestID     string    `json:"request_id"`
	CreditNoteID  string    `json:"credit_note_id"`
	// Number is the credit note's, for the stock ledger.
	Number                  string            `json:"number"`
	Lines                   []SalesReturnLine `json:"lines"`
	RequestedByMembershipID string            `json:"requested_by_membership_id"`
	OccurredAtUTC           time.Time         `json:"occurred_at_utc"`
}

// TopicSalesReturnReversalRequestedV1 is the canonical wire alias.
const TopicSalesReturnReversalRequestedV1 = "orders.sales_return_reversal_requested.v1"

// Topic returns the canonical wire alias.
func (SalesReturnReversalRequestedV1) Topic() string { return TopicSalesReturnReversalRequestedV1 }

// OccurredAt returns the domain timestamp.
func (e SalesReturnReversalRequestedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e SalesReturnReversalRequestedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = SalesReturnReversalRequestedV1{}
	_              = register(SalesReturnReversalRequestedV1{})
)
