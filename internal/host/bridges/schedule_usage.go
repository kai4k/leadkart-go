package bridges

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	companysettingscommand "github.com/leadkart/leadkart-go/internal/companysettings/app/command"
	inventoryquery "github.com/leadkart/leadkart-go/internal/inventory/app/query"
)

// ScheduleUsage binds the company settings port (which drug schedule classes do products carry) to
// Inventory's ScheduleUsageHandler.
type ScheduleUsage struct {
	Query inventoryquery.ScheduleUsageHandler
}

var _ companysettingscommand.ScheduleUsageReader = ScheduleUsage{}

// ProductsWithSchedule satisfies the company settings schedule-usage port.
func (b ScheduleUsage) ProductsWithSchedule(ctx context.Context, tenantID tenancy.ID) (int64, error) {
	return b.Query.ProductsWithAnyClass(ctx, tenantID)
}
