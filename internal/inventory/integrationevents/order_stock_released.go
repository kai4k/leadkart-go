package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// OrderStockReleasedV1 — Inventory's answer to an order sent back to quotation (orders.order_reopened.v1): what the order
// still held went back to available, once per ReleaseRequestID (BatchCount batches; 0 when nothing was held), and the
// confirm's reservation, if it had not run, was voided. A redelivered reopen is answered again with the same answer. The
// order waits for it before it may be confirmed again. Wire alias `inventory.order_stock_released.v1`. Tenant-scoped.
type OrderStockReleasedV1 struct {
	OrderID          uuid.UUID `json:"order_id"`
	ReleaseRequestID uuid.UUID `json:"release_request_id"`
	BatchCount       int       `json:"batch_count"`
	TenantIDClaim    uuid.UUID `json:"tenant_id"`
	OccurredAtUTC    time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (OrderStockReleasedV1) Topic() string { return "inventory.order_stock_released.v1" }

// OccurredAt returns the domain timestamp.
func (e OrderStockReleasedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e OrderStockReleasedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = OrderStockReleasedV1{}
	_              = register(OrderStockReleasedV1{})
)
