package bridges

import (
	"context"

	crmquery "github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
)

// CustomerKeys binds Orders' CustomerKeyReader (which CRM customer does this workbook key name) to CRM's
// CustomersByKeyHandler.
type CustomerKeys struct {
	Query crmquery.CustomersByKeyHandler
}

var _ orderscommand.CustomerKeyReader = CustomerKeys{}

// CustomersByKey answers key to the customer's lead id; a key no customer holds is absent.
func (b CustomerKeys) CustomersByKey(ctx context.Context, tenantID tenant.ID, keys []string) (map[string]string, error) {
	return b.Query.Handle(ctx, crmquery.CustomersByKeyQuery{TenantID: tenantID, Keys: keys})
}
