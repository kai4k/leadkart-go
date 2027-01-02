package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// SalesReturnReversalAbandonedV1 says a person stopped waiting for the stock module to answer one reversal attempt;
// it refuses the attempt if undecided and repeats its answer if decided. TenantScoped.
type SalesReturnReversalAbandonedV1 struct {
	TenantIDClaim           uuid.UUID `json:"tenant_id"`
	RequestID               string    `json:"request_id"`
	CreditNoteID            string    `json:"credit_note_id"`
	AbandonedByMembershipID string    `json:"abandoned_by_membership_id"`
	OccurredAtUTC           time.Time `json:"occurred_at_utc"`
}

// TopicSalesReturnReversalAbandonedV1 is the canonical wire alias.
const TopicSalesReturnReversalAbandonedV1 = "orders.sales_return_reversal_abandoned.v1"

// Topic returns the canonical wire alias.
func (SalesReturnReversalAbandonedV1) Topic() string { return TopicSalesReturnReversalAbandonedV1 }

// OccurredAt returns the domain timestamp.
func (e SalesReturnReversalAbandonedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e SalesReturnReversalAbandonedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = SalesReturnReversalAbandonedV1{}
	_              = register(SalesReturnReversalAbandonedV1{})
)
