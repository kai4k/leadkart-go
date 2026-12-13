package bridges

import (
	"context"

	crmquery "github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	dispatchcommand "github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// CustomerAddress binds Dispatch's address check (may goods leave for this customer: does the lead
// have an address and a pincode) to CRM's read. It is a plain query bridge: Dispatch asks it before the
// note's own transaction and on no transaction of its own (the dispatch is a saga, design X4E §2).
type CustomerAddress struct {
	Facts crmquery.LeadAddressFactsHandler
}

var _ dispatchcommand.CustomerAddressReader = CustomerAddress{}

// AddressFacts answers Dispatch's question from CRM's read.
func (b CustomerAddress) AddressFacts(ctx context.Context, tenantID tenant.ID, leadID string) (dispatchcommand.AddressFacts, error) {
	f, err := b.Facts.Handle(ctx, crmquery.LeadAddressFactsQuery{TenantID: tenantID, LeadID: crmlead.ID(leadID)})
	if err != nil {
		return dispatchcommand.AddressFacts{}, err
	}
	return dispatchcommand.AddressFacts{Name: f.Name, HasAddress: f.HasAddress, HasPincode: f.HasPincode}, nil
}
