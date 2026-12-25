package bridges

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	ordersquery "github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// CompanyGSTIN binds Orders' returns to Identity's CompanyGSTHandler.
type CompanyGSTIN struct {
	Query identityquery.CompanyGSTHandler
}

var _ ordersquery.CompanyGSTINReader = CompanyGSTIN{}

// CompanyGSTIN answers the company's GSTIN, "" when it has none.
func (b CompanyGSTIN) CompanyGSTIN(ctx context.Context, tenantID tenancy.ID) (string, error) {
	v, err := b.Query.Handle(ctx, identityquery.CompanyGSTQuery{TenantID: tenantID})
	if err != nil {
		return "", err
	}
	return v.GSTIN, nil
}
