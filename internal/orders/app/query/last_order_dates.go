package query

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// LastOrderDatesReader reads when customers last ordered. The pg adapter reads orders.orders.
type LastOrderDatesReader interface {
	// LastOrderDates answers, per lead, when its newest confirmed order that was not cancelled was
	// confirmed; a lead with no such order is absent.
	LastOrderDates(ctx context.Context, tenantID tenancy.ID, leadIDs []string) (map[string]time.Time, error)
}

// LastOrderDatesQuery asks when each of the leads last ordered.
type LastOrderDatesQuery struct {
	TenantID tenancy.ID
	LeadIDs  []string
}

// LastOrderDatesHandler is the read CRM's reorder follow-up asks of Orders (ADR 0085).
type LastOrderDatesHandler struct {
	orders LastOrderDatesReader
}

// NewLastOrderDatesHandler wires the handler.
func NewLastOrderDatesHandler(orders LastOrderDatesReader) LastOrderDatesHandler {
	if orders == nil {
		panic("orders query: NewLastOrderDatesHandler requires a LastOrderDatesReader")
	}
	return LastOrderDatesHandler{orders: orders}
}

// Handle answers the last order date of each lead that has ordered.
func (h LastOrderDatesHandler) Handle(ctx context.Context, q LastOrderDatesQuery) (map[string]time.Time, error) {
	dates, err := h.orders.LastOrderDates(ctx, q.TenantID, q.LeadIDs)
	if err != nil {
		return nil, fmt.Errorf("last order dates: %w", err)
	}
	return dates, nil
}
