package bridges

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	homequery "github.com/leadkart/leadkart-go/internal/home/app/query"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// CompanyGaps binds the Home's data-completeness question (what does this company's profile miss) to
// Identity's CompanyGapsHandler, which owns the rule.
type CompanyGaps struct {
	Query identityquery.CompanyGapsHandler
}

var _ homequery.CompanyGapReader = CompanyGaps{}

// CompanyGaps answers the company profile's gaps, in the tenant's order.
func (b CompanyGaps) CompanyGaps(ctx context.Context, tenantID tenancy.ID) ([]completeness.Gap, error) {
	return b.Query.Handle(ctx, identityquery.CompanyGapsQuery{TenantID: tenant.ID(tenantID)})
}
