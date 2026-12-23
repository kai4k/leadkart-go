package bridges

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	companysettingscommand "github.com/leadkart/leadkart-go/internal/companysettings/app/command"
	ordersquery "github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// NumberSeries binds the company settings port (what the invoice and credit-note series printed this
// financial year) to Orders' NumberSeriesHandler.
type NumberSeries struct {
	Query ordersquery.NumberSeriesHandler
}

var _ companysettingscommand.NumberSeriesReader = NumberSeries{}

// SeriesThisYear satisfies the company settings number-series port.
func (b NumberSeries) SeriesThisYear(ctx context.Context, tenantID tenancy.ID) (commercepolicy.IssuedSeries, error) {
	return b.Query.Handle(ctx, ordersquery.NumberSeriesQuery{TenantID: tenantID})
}
