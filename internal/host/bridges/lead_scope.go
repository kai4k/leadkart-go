// lead_scope.go — the data the shared lead-scope rule (common/leadscope, ADR 0075) reads from other
// modules: which member each lead is assigned to (CRM) and which lead an order belongs to (Orders).
// Each consumer declares its own LeadSource port; the bridges only convert.
package bridges

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	crmquery "github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	dispatchcommand "github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	ordersquery "github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// LeadAssignments answers each consumer's LeadSource port from CRM's LeadAssignmentsHandler.
type LeadAssignments struct {
	Query crmquery.LeadAssignmentsHandler
}

// LeadIDsAssignedTo satisfies the consumers' LeadSource ports.
func (b LeadAssignments) LeadIDsAssignedTo(ctx context.Context, tenantID tenancy.ID, members []string) ([]string, error) {
	return b.Query.Handle(ctx, crmquery.LeadAssignmentsQuery{TenantID: tenancy.ID(tenantID), Members: members})
}

// AssigneeOf satisfies the consumers' LeadSource ports.
func (b LeadAssignments) AssigneeOf(ctx context.Context, tenantID tenancy.ID, leadID string) (string, bool, error) {
	return b.Query.AssigneeOf(ctx, tenancy.ID(tenantID), crmlead.ID(leadID))
}

// OrderLeads answers Dispatch's OrderLeadResolver (ADR 0076 N-9: a consignment note follows its
// order's lead scope) from Orders' LeadOfOrderHandler.
type OrderLeads struct {
	Query ordersquery.LeadOfOrderHandler
}

// LeadOfOrder satisfies dispatchapp.OrderLeadResolver.
func (b OrderLeads) LeadOfOrder(ctx context.Context, tenantID tenancy.ID, orderID string) (string, bool, error) {
	r, err := b.Query.Handle(ctx, ordersquery.LeadOfOrderQuery{TenantID: tenancy.ID(tenantID), OrderID: orderID})
	return r.LeadID, r.Found, err
}

// OrderShipment satisfies dispatch's command.ShipmentReader.
func (b OrderLeads) OrderShipment(ctx context.Context, tenantID tenancy.ID, orderID string) (dispatchcommand.Shipment, error) {
	r, err := b.Query.Handle(ctx, ordersquery.LeadOfOrderQuery{TenantID: tenancy.ID(tenantID), OrderID: orderID})
	if err != nil {
		return dispatchcommand.Shipment{}, err
	}
	state := order.State(r.State)
	return dispatchcommand.Shipment{
		AwaitsNote:       state == order.StatePacked || state == order.StateInvoiced,
		OutAndUnreturned: state == order.StateDispatched && !r.GoodsReturned,
		Returned:         r.GoodsReturned,
	}, nil
}
