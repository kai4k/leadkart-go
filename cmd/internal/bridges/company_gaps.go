package bridges

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	homequery "github.com/leadkart/leadkart-go/internal/home/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// CompanyGaps binds GET /data-completeness's question (what does this company's profile miss) to
// Identity's tenant, which owns the rule (Tenant.MissingFields: gstin blocks quoting, invoicing and
// purchasing; the address state blocks invoicing), so the answer never restates it.
type CompanyGaps struct {
	Tenants tenant.Repository
}

var _ homequery.CompanyGapReader = CompanyGaps{}

// CompanyGaps answers the company profile's gaps, in the tenant's order.
func (b CompanyGaps) CompanyGaps(ctx context.Context, tenantID tenancy.ID) ([]completeness.Gap, error) {
	t, err := b.Tenants.GetByID(ctx, tenant.ID(string(tenantID)))
	if err != nil {
		return nil, fmt.Errorf("company gaps: %w", err)
	}
	return t.MissingFields(), nil
}
