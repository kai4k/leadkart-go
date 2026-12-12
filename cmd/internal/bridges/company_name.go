package bridges

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	homequery "github.com/leadkart/leadkart-go/internal/home/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// CompanyName binds the Home's question (what is this company called) to Identity's
// tenant repository, which owns the name.
type CompanyName struct {
	Tenants tenant.Repository
}

var _ homequery.CompanyNamer = CompanyName{}

// Name answers the company's display name.
func (b CompanyName) Name(ctx context.Context, tenantID tenancy.ID) (string, error) {
	t, err := b.Tenants.GetByID(ctx, tenant.ID(string(tenantID)))
	if err != nil {
		return "", fmt.Errorf("company name: %w", err)
	}
	return t.DisplayName(), nil
}
