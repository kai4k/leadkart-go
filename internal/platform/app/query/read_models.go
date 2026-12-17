package query

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
)

// The read models the query handlers read through (a one-method model is a …er). Each names only the
// one read its handler makes, so a handler cannot reach a Repository's writes; the pg repositories
// bind to them at the composition root (TestArch_QueryHandlersReadThroughReadModels).

// LeadAccountLoader loads a company's lead account.
type LeadAccountLoader interface {
	GetByTenant(ctx context.Context, tenantID leadaccount.TenantID) (*leadaccount.LeadAccount, error)
}
