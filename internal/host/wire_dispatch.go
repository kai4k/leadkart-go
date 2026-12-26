// wire_dispatch.go — the composition root of the Dispatch module (ADR 0063, design X4E §2).

package host

import (
	"github.com/leadkart/leadkart-go/internal/host/bridges"

	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	crmquery "github.com/leadkart/leadkart-go/internal/crm/app/query"

	dispatchapp "github.com/leadkart/leadkart-go/internal/dispatch/app"
	dispatchservice "github.com/leadkart/leadkart-go/internal/dispatch/service"

	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
)

// WireDispatch builds the Dispatch module per ADR 0063 (BRD §6.6) with the production bridges.
func WireDispatch(deps Deps) dispatchapp.Application {
	pool, tx := deps.Pool, deps.Tx
	leads := crmadapters.NewLeadDirectory(pool, tx)
	policy := ordersadapters.NewPolicyReplicaRepository(pool, tx)
	return dispatchservice.NewApplication(pool, tx, deps.Now, dispatchservice.Neighbours{
		Numbers:         ordersadapters.NewOrderNumbers(pool, tx),
		Contacts:        leads,
		Customers:       leads,
		Addresses:       bridges.CustomerAddress{Facts: crmquery.NewLeadAddressFactsHandler(leads)},
		EwayRule:        bridges.DispatchEwayRule{Policy: policy},
		BusinessDay:     bridges.CrmBusinessDay{Policy: policy},
		LeadTeam:        NewProductionHierarchyReader(tx),
		LeadAssignments: bridges.NewLeadAssignments(tx),
		OrderLeads:      bridges.NewOrderLeads(tx),
		Shipments:       bridges.NewOrderLeads(tx),
	})
}
