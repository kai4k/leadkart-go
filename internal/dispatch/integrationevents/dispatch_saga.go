// Dispatch's half of the dispatch saga (design X4E §2): the request that starts an attempt and the failure it
// ends in. The note ends dispatched through ConsignmentNoteDispatchedV1 (consignment_note.go).
package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// ConsignmentDispatchRequestedV1 — a consignment note moved to dispatching: one attempt to send the order's goods, asked of Orders (or the same attempt sent again while stalled). Wire alias `dispatch.consignment_dispatch_requested.v1`. Tenant-scoped.
type ConsignmentDispatchRequestedV1 struct {
	ConsignmentNoteID     uuid.UUID `json:"consignment_note_id"`
	OrderID               uuid.UUID `json:"order_id"`
	AttemptID             uuid.UUID `json:"attempt_id"`
	DocketNumber          string    `json:"docket_number"`
	RequestedByMembership uuid.UUID `json:"requested_by_membership"`
	TenantIDClaim         uuid.UUID `json:"tenant_id"`
	OccurredAtUTC         time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (ConsignmentDispatchRequestedV1) Topic() string {
	return "dispatch.consignment_dispatch_requested.v1"
}

// OccurredAt returns the domain timestamp.
func (e ConsignmentDispatchRequestedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e ConsignmentDispatchRequestedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = ConsignmentDispatchRequestedV1{}
	_              = register(ConsignmentDispatchRequestedV1{})
)

// ConsignmentDispatchFailedV1 — an attempt ended: the order or the stock refused, so the note is dispatch_failed (it may be tried again). Reason is the code the refusing module gave. Wire alias `dispatch.consignment_dispatch_failed.v1`. Tenant-scoped.
type ConsignmentDispatchFailedV1 struct {
	ConsignmentNoteID     uuid.UUID `json:"consignment_note_id"`
	OrderID               uuid.UUID `json:"order_id"`
	AttemptID             uuid.UUID `json:"attempt_id"`
	Reason                string    `json:"reason"`
	RequestedByMembership uuid.UUID `json:"requested_by_membership"`
	TenantIDClaim         uuid.UUID `json:"tenant_id"`
	OccurredAtUTC         time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (ConsignmentDispatchFailedV1) Topic() string { return "dispatch.consignment_dispatch_failed.v1" }

// OccurredAt returns the domain timestamp.
func (e ConsignmentDispatchFailedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e ConsignmentDispatchFailedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = ConsignmentDispatchFailedV1{}
	_              = register(ConsignmentDispatchFailedV1{})
)
