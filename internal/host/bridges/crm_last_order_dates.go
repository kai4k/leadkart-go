// crm_last_order_dates.go — when each customer last ordered, for CRM's reorder follow-up scan.
package bridges

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	ordersquery "github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// CrmLastOrders answers CRM's jobs.LastOrderReader through Orders' query.
type CrmLastOrders struct {
	orders ordersquery.LastOrderDatesHandler
}

// NewCrmLastOrders wires the bridge.
func NewCrmLastOrders(orders ordersquery.LastOrderDatesHandler) CrmLastOrders {
	return CrmLastOrders{orders: orders}
}

// LastOrderDates satisfies crm's jobs.LastOrderReader.
func (b CrmLastOrders) LastOrderDates(ctx context.Context, tenantID tenancy.ID, leadIDs []string) (map[string]time.Time, error) {
	dates, err := b.orders.Handle(ctx, ordersquery.LastOrderDatesQuery{TenantID: tenantID, LeadIDs: leadIDs})
	if err != nil {
		return nil, fmt.Errorf("read the last orders: %w", err)
	}
	return dates, nil
}
