package query

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// OrderLeadReader reads what other modules ask of one order. The pg adapter reads orders.orders.
type OrderLeadReader interface {
	// LeadOfOrder answers the order's facts; Found is false for an order the tenant does not have.
	LeadOfOrder(ctx context.Context, tenantID tenancy.ID, orderID string) (LeadOfOrderResult, error)
}

// LeadOfOrderQuery asks which lead an order belongs to.
type LeadOfOrderQuery struct {
	TenantID tenancy.ID
	OrderID  string
}

// LeadOfOrderResult is the answer: Found false is an order the company does not have.
type LeadOfOrderResult struct {
	LeadID string
	Found  bool
	// State is the order's state; GoodsReturned whether a credit note took goods of it back.
	State         string
	GoodsReturned bool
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
	r, err := h.orders.LeadOfOrder(ctx, q.TenantID, q.OrderID)
	if err != nil {
		return LeadOfOrderResult{}, fmt.Errorf("lead of order: %w", err)
	}
	return r, nil
}
