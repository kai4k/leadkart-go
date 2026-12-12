package bridges

import (
	"context"

	companysettingscommand "github.com/leadkart/leadkart-go/internal/companysettings/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	inventoryquery "github.com/leadkart/leadkart-go/internal/inventory/app/query"
)

// ScheduleUsage binds the company settings port (which drug schedule classes do products carry) to
// Inventory's ScheduleUsageHandler.
type ScheduleUsage struct {
	Query inventoryquery.ScheduleUsageHandler
}

var _ companysettingscommand.ScheduleUsageReader = ScheduleUsage{}

// ProductsWithSchedule satisfies the company settings schedule-usage port.
func (b ScheduleUsage) ProductsWithSchedule(ctx context.Context, tenantID tenant.ID) (int64, error) {
	return b.Query.ProductsWithAnyClass(ctx, tenantID)
}
