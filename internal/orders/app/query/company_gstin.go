package query

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// CompanyGSTINReader reads the company's current GSTIN from Identity; "" when it has none.
type CompanyGSTINReader interface {
	CompanyGSTIN(ctx context.Context, tenantID tenancy.ID) (string, error)
}
