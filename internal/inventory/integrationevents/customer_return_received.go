package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// CustomerReturnReceivedV1 — Inventory's answer to orders.sales_return_requested.v1: the goods of the credit note are
// back in their batches. A repeated request is answered again; the goods move once. Wire alias
// `inventory.customer_return_received.v1`. Tenant-scoped.
type CustomerReturnReceivedV1 struct {
	CreditNoteID  uuid.UUID `json:"credit_note_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (CustomerReturnReceivedV1) Topic() string { return "inventory.customer_return_received.v1" }

// OccurredAt returns the domain timestamp.
func (e CustomerReturnReceivedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e CustomerReturnReceivedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = CustomerReturnReceivedV1{}
	_              = register(CustomerReturnReceivedV1{})
)
