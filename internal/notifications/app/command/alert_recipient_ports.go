package command

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// LeadAssignerResolver names who hands a company's new leads out.
type LeadAssignerResolver interface {
	LeadAssigners(ctx context.Context, tenantID tenancy.ID) ([]memberid.ID, error)
}

// CompanyAdminResolver names who looks after the company's own records.
type CompanyAdminResolver interface {
	CompanyAdmins(ctx context.Context, tenantID tenancy.ID) ([]memberid.ID, error)
}
