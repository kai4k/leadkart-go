package query

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// OrderLeadReader reads the customer lead an order belongs to. The pg adapter reads orders.orders.
type OrderLeadReader interface {
	// LeadOfOrder answers the order's customer lead and whether the order exists in the tenant.
	LeadOfOrder(ctx context.Context, tenantID tenancy.ID, orderID string) (leadID string, found bool, err error)
}

// LeadOfOrderQuery asks which lead an order belongs to.
type LeadOfOrderQuery struct {
	TenantID tenant.ID
	OrderID  string
}

// LeadOfOrderResult is the answer: Found false is an order the company does not have.
type LeadOfOrderResult struct {
	LeadID string
	Found  bool
}

// LeadOfOrderHandler is the read other modules ask of Orders (a consignment note follows its
// order's lead scope, ADR 0076 N-9): they hold this query, never the Orders tables.
type LeadOfOrderHandler struct {
	orders OrderLeadReader
}

// NewLeadOfOrderHandler wires the handler.
func NewLeadOfOrderHandler(orders OrderLeadReader) LeadOfOrderHandler {
	if orders == nil {
		panic("orders query: NewLeadOfOrderHandler requires an OrderLeadReader")
	}
	return LeadOfOrderHandler{orders: orders}
}

// Handle answers the order's lead.
func (h LeadOfOrderHandler) Handle(ctx context.Context, q LeadOfOrderQuery) (LeadOfOrderResult, error) {
	lead, found, err := h.orders.LeadOfOrder(ctx, tenancy.ID(q.TenantID.String()), q.OrderID)
	if err != nil {
		return LeadOfOrderResult{}, fmt.Errorf("lead of order: %w", err)
	}
	return LeadOfOrderResult{LeadID: lead, Found: found}, nil
}
