package bridges

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	homequery "github.com/leadkart/leadkart-go/internal/home/app/query"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// CompanyName binds the Home's question (what is this company called) to Identity's
// CompanyNameHandler, which owns the name.
type CompanyName struct {
	Query identityquery.CompanyNameHandler
}

var _ homequery.CompanyNamer = CompanyName{}

// Name answers the company's display name.
func (b CompanyName) Name(ctx context.Context, tenantID tenancy.ID) (string, error) {
	return b.Query.Handle(ctx, identityquery.CompanyNameQuery{TenantID: tenant.ID(tenantID)})
}
