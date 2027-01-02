package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// CustomerReturnReversedV1 — the goods a reversed credit note had returned are out of their batches again.
// RequestID is the reversal attempt. Wire alias `inventory.customer_return_reversed.v1`. Tenant-scoped.
type CustomerReturnReversedV1 struct {
	RequestID     uuid.UUID `json:"request_id"`
	CreditNoteID  uuid.UUID `json:"credit_note_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (CustomerReturnReversedV1) Topic() string { return "inventory.customer_return_reversed.v1" }

// OccurredAt returns the domain timestamp.
func (e CustomerReturnReversedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e CustomerReturnReversedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// CustomerReturnReversalRefusedV1 — nothing moved: a batch is gone (batch_not_found) or no longer holds the
// returned units (stock_moved, with the batch number and how many are missing). Wire alias
// `inventory.customer_return_reversal_refused.v1`. Tenant-scoped.
type CustomerReturnReversalRefusedV1 struct {
	RequestID     uuid.UUID `json:"request_id"`
	CreditNoteID  uuid.UUID `json:"credit_note_id"`
	Reason        string    `json:"reason"`
	BatchNumber   string    `json:"batch_number,omitzero"`
	ShortQty      int64     `json:"short_qty,omitzero"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (CustomerReturnReversalRefusedV1) Topic() string {
	return "inventory.customer_return_reversal_refused.v1"
}

// OccurredAt returns the domain timestamp.
func (e CustomerReturnReversalRefusedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e CustomerReturnReversalRefusedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = CustomerReturnReversedV1{}
	_              = register(CustomerReturnReversedV1{})
	_ TenantScoped = CustomerReturnReversalRefusedV1{}
	_              = register(CustomerReturnReversalRefusedV1{})
)
