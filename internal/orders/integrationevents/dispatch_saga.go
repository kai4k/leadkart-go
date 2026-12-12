// Orders' half of the dispatch saga (design X4E §2): the hub that locks the order, hands the confirmed items
// to Inventory and tells Dispatch how the attempt ended. Orders' tenant_id is a uuid here, as in every module.
package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// DispatchItem is one product of an order's confirmed items, summed per product.
type DispatchItem struct {
	ProductID uuid.UUID `json:"product_id"`
	Quantity  int64     `json:"quantity"`
}

// OrderDispatchStartedV1 — the order was locked (invoiced to dispatching) for an attempt; Inventory ships its hold against Items. Wire alias `orders.order_dispatch_started.v1`. Tenant-scoped.
type OrderDispatchStartedV1 struct {
	OrderID               uuid.UUID      `json:"order_id"`
	ConsignmentNoteID     uuid.UUID      `json:"consignment_note_id"`
	AttemptID             uuid.UUID      `json:"attempt_id"`
	Items                 []DispatchItem `json:"items"`
	RequestedByMembership uuid.UUID      `json:"requested_by_membership"`
	TenantIDClaim         uuid.UUID      `json:"tenant_id"`
	OccurredAtUTC         time.Time      `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (OrderDispatchStartedV1) Topic() string { return "orders.order_dispatch_started.v1" }

// OccurredAt returns the domain timestamp.
func (e OrderDispatchStartedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantIDString satisfies [TenantScoped].
func (e OrderDispatchStartedV1) TenantIDString() string { return e.TenantIDClaim.String() }

var (
	_ TenantScoped = OrderDispatchStartedV1{}
	_              = register(OrderDispatchStartedV1{})
)

// OrderDispatchedV1 — the stock shipped and the order is dispatched. Wire alias `orders.order_dispatched.v1`. Tenant-scoped.
type OrderDispatchedV1 struct {
	OrderID                uuid.UUID `json:"order_id"`
	ConsignmentNoteID      uuid.UUID `json:"consignment_note_id"`
	AttemptID              uuid.UUID `json:"attempt_id"`
	DispatchedByMembership uuid.UUID `json:"dispatched_by_membership"`
	TenantIDClaim          uuid.UUID `json:"tenant_id"`
	OccurredAtUTC          time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (OrderDispatchedV1) Topic() string { return "orders.order_dispatched.v1" }

// OccurredAt returns the domain timestamp.
func (e OrderDispatchedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantIDString satisfies [TenantScoped].
func (e OrderDispatchedV1) TenantIDString() string { return e.TenantIDClaim.String() }

var (
	_ TenantScoped = OrderDispatchedV1{}
	_              = register(OrderDispatchedV1{})
)

// OrderDispatchRefusedV1 — the attempt was refused at the start by Orders, or after Inventory refused (the order is back to invoiced). Reason is the code of the refusing module. Wire alias `orders.order_dispatch_refused.v1`. Tenant-scoped.
type OrderDispatchRefusedV1 struct {
	OrderID           uuid.UUID `json:"order_id"`
	ConsignmentNoteID uuid.UUID `json:"consignment_note_id"`
	AttemptID         uuid.UUID `json:"attempt_id"`
	Reason            string    `json:"reason"`
	TenantIDClaim     uuid.UUID `json:"tenant_id"`
	OccurredAtUTC     time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (OrderDispatchRefusedV1) Topic() string { return "orders.order_dispatch_refused.v1" }

// OccurredAt returns the domain timestamp.
func (e OrderDispatchRefusedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantIDString satisfies [TenantScoped].
func (e OrderDispatchRefusedV1) TenantIDString() string { return e.TenantIDClaim.String() }

var (
	_ TenantScoped = OrderDispatchRefusedV1{}
	_              = register(OrderDispatchRefusedV1{})
)
