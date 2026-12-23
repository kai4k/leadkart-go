package bridges

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	crmquery "github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// LeadOwner answers who a customer lead is assigned to, from CRM's LeadOwnerHandler.
type LeadOwner struct {
	Query crmquery.LeadOwnerHandler
}

// OwnerOf returns the member the lead is assigned to; ok is false for an unassigned or unknown lead.
func (b LeadOwner) OwnerOf(ctx context.Context, tenantID tenancy.ID, leadID string) (memberid.ID, bool, error) {
	v, err := b.Query.Handle(ctx, crmquery.LeadOwnerQuery{TenantID: tenantID, LeadID: crmlead.ID(leadID)})
	return v.Owner, v.Found, err
}
