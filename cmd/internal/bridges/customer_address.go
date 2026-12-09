package bridges

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	crmquery "github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	dispatchcommand "github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// CustomerAddress binds Dispatch's address step (may goods leave for this customer: does the lead
// have an address and a pincode) to CRM's read. It is one part of the dispatch transaction (ADR 0072):
// the read joins it, and without one it fails closed rather than reading on a connection of its own.
type CustomerAddress struct {
	Facts crmquery.LeadAddressFactsHandler
}

var _ dispatchcommand.CustomerAddressReader = CustomerAddress{}

// AddressFacts answers Dispatch's question from CRM's read, inside the dispatch transaction.
func (b CustomerAddress) AddressFacts(ctx context.Context, tenantID tenant.ID, leadID string) (dispatchcommand.AddressFacts, error) {
	if err := pg.RequireTx(ctx); err != nil {
		return dispatchcommand.AddressFacts{}, fmt.Errorf("customer address: %w", err)
	}
	f, err := b.Facts.Handle(ctx, crmquery.LeadAddressFactsQuery{TenantID: tenantID, LeadID: crmlead.ID(leadID)})
	if err != nil {
		return dispatchcommand.AddressFacts{}, err
	}
	return dispatchcommand.AddressFacts{Name: f.Name, HasAddress: f.HasAddress, HasPincode: f.HasPincode}, nil
}
