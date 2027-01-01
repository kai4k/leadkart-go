package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// ReservedAllocation is one batch a reservation holds, with the facts printed on its packs (what
// the invoice and the pick list print).
type ReservedAllocation struct {
	ProductID   uuid.UUID `json:"product_id"`
	BatchID     uuid.UUID `json:"batch_id"`
	BatchNumber string    `json:"batch_number"`
	// ManufacturerName is "" when the batch records none.
	ManufacturerName string `json:"manufacturer_name,omitempty"`
	// ExpiryMonth is the printed expiry, "YYYY-MM".
	ExpiryMonth string `json:"expiry_month"`
	// ManufacturedOn is "YYYY-MM-DD"; absent when the batch records no manufacture date.
	ManufacturedOn string `json:"manufactured_on,omitempty"`
	MRPPaise       int64  `json:"mrp_paise"`
	Quantity       int64  `json:"quantity"`
}

// OrderStockReservedV1 says Inventory holds the whole of a confirmed order's stock, in these batches.
// It answers the confirm's reservation request (orders.order_confirmed.v1 reservation_request_id);
// the shortfall answer is [StockReservationFailedV1]. TenantScoped.
type OrderStockReservedV1 struct {
	TenantIDClaim        uuid.UUID            `json:"tenant_id"`
	OrderID              uuid.UUID            `json:"order_id"`
	ReservationRequestID uuid.UUID            `json:"reservation_request_id"`
	Allocations          []ReservedAllocation `json:"allocations"`
	ReservedAtUTC        time.Time            `json:"reserved_at_utc"`
}

// Topic returns the canonical wire alias.
func (OrderStockReservedV1) Topic() string { return "inventory.order_stock_reserved.v1" }

// OccurredAt returns the domain timestamp.
func (e OrderStockReservedV1) OccurredAt() time.Time { return e.ReservedAtUTC }

// TenantID satisfies [TenantScoped].
func (e OrderStockReservedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// Compile-time + runtime registration.
var (
	_ TenantScoped = OrderStockReservedV1{}

	_ = register(OrderStockReservedV1{})
)
