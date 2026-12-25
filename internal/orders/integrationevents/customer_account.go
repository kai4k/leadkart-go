package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// OrdersCustomerAccountClosedV1 answers CRM's request to undo a conversion: the customer has no commerce and may
// no longer be quoted.
type OrdersCustomerAccountClosedV1 struct {
	LeadID                  uuid.UUID `json:"lead_id"`
	TenantIDClaim           uuid.UUID `json:"tenant_id"`
	RequestedByMembershipID uuid.UUID `json:"requested_by_membership_id"`
	OccurredAtUTC           time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (OrdersCustomerAccountClosedV1) Topic() string { return "orders.customer_account_closed.v1" }

// OccurredAt returns the domain timestamp.
func (e OrdersCustomerAccountClosedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e OrdersCustomerAccountClosedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// OrdersCustomerAccountCloseRefusedV1 answers that the customer cannot be closed; Reason is a stable code.
type OrdersCustomerAccountCloseRefusedV1 struct {
	LeadID        uuid.UUID `json:"lead_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	Reason        string    `json:"reason"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (OrdersCustomerAccountCloseRefusedV1) Topic() string {
	return "orders.customer_account_close_refused.v1"
}

// OccurredAt returns the domain timestamp.
func (e OrdersCustomerAccountCloseRefusedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e OrdersCustomerAccountCloseRefusedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = OrdersCustomerAccountClosedV1{}
	_ TenantScoped = OrdersCustomerAccountCloseRefusedV1{}
	_              = register(OrdersCustomerAccountClosedV1{})
	_              = register(OrdersCustomerAccountCloseRefusedV1{})
)
