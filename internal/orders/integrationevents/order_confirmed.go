package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// OrderLineItem is the wire shape of one confirmed order line. Carries the
// product + quantity an Inventory stock-reservation subscriber needs; prices
// ride along for downstream display. All ints are paise / basis points.
type OrderLineItem struct {
	ProductID     string `json:"product_id"`
	SKU           string `json:"sku"`
	Quantity      int32  `json:"quantity"`
	UnitSalePaise int64  `json:"unit_sale_paise"`
	GstRateBps    int32  `json:"gst_rate_bps"`
	// FreeQuantity are a scheme's free units: reserved with Quantity, worth nothing.
	FreeQuantity int32 `json:"free_quantity,omitzero"`
}

// OrderConfirmedV1 signals an Order moved to `confirmed` (token paid, stock to
// be reserved). TenantScoped — consumed by Inventory (reserve stock for the
// confirmed lines) per ADR 0063 §4. Enriched: the confirming command supplies
// the line snapshot the bare AdvancedEvent cannot carry, then publishes this
// via the OutboxEnqueuer inside the order's UoW tx.
type OrderConfirmedV1 struct {
	OrderID                 string          `json:"order_id"`
	TenantIDClaim           uuid.UUID       `json:"tenant_id"`
	CustomerLeadID          string          `json:"customer_lead_id"`
	Items                   []OrderLineItem `json:"items"`
	GrandTotalPaise         int64           `json:"grand_total_paise"`
	ConfirmedAtUTC          time.Time       `json:"confirmed_at_utc"`
	ConfirmedByMembershipID string          `json:"confirmed_by_membership_id"`
	// ReservationRequestID is the request Inventory reserves the order's stock under, minted by the confirm (apply credit
	// plan 2 T8): Inventory decides it once, so a redelivered or replayed confirm reserves nothing again, and an order sent
	// back to quotation voids it if it has not run yet. Optional on the released topic (ADR 0082); Inventory refuses a
	// confirm without one.
	ReservationRequestID string `json:"reservation_request_id,omitzero"`
	// SellerMembershipID is the member the booking counts for.
	SellerMembershipID string `json:"seller_membership_id,omitzero"`
}

// TopicOrderConfirmedV1 is the canonical wire alias.
const TopicOrderConfirmedV1 = "orders.order_confirmed.v1"

// Topic returns the canonical wire alias.
func (OrderConfirmedV1) Topic() string { return TopicOrderConfirmedV1 }

// OccurredAt returns the domain timestamp.
func (e OrderConfirmedV1) OccurredAt() time.Time { return e.ConfirmedAtUTC }

// TenantID satisfies [TenantScoped].
func (e OrderConfirmedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = OrderConfirmedV1{}
	_              = register(OrderConfirmedV1{})
)
