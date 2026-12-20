package bridges

import (
	"context"

	crmquery "github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// SupplyStates answers Orders' question (which two parties is this sale taxed between, PUR-I26) from
// Identity's company record (CompanyGSTHandler) and CRM's lead (LeadPartyHandler).
type SupplyStates struct {
	Company identityquery.CompanyGSTHandler
	Leads   crmquery.LeadPartyHandler
}

var _ orderscommand.SupplyStatesReader = SupplyStates{}

// Seller answers the company as recorded: GSTState "" without a GSTIN. It never fills a state from
// another field: Orders refuses a sale with a party's field missing (GOR-I1, GOR-I2).
func (b SupplyStates) Seller(ctx context.Context, tenantID tenant.ID) (quotation.Seller, error) {
	v, err := b.Company.Handle(ctx, identityquery.CompanyGSTQuery{TenantID: tenantID})
	if err != nil {
		return quotation.Seller{}, err
	}
	return quotation.Seller{ID: tenantID.String(), Name: v.Name, GSTState: v.StateCode, HasState: v.HasAddressState}, nil
}

// Buyer answers the customer lead as recorded; a lead the company does not have (or not a lead id)
// answers a buyer with no state, which the handler refuses on its own terms.
func (b SupplyStates) Buyer(ctx context.Context, tenantID tenant.ID, leadID string) (quotation.Buyer, error) {
	out := quotation.Buyer{LeadID: leadID}
	if leadID == "" {
		return out, nil
	}
	v, err := b.Leads.Handle(ctx, crmquery.LeadPartyQuery{TenantID: tenantID, LeadID: crmlead.ID(leadID)})
	if err != nil {
		return quotation.Buyer{}, err
	}
	if v.Found {
		out.Name, out.State, out.GSTIN = v.Name, v.StateCode, v.GSTIN
	}
	return out, nil
}
