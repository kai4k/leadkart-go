// wire_crm.go — the composition root of the CRM module (ADR 0060).

package host

import (
	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	crmservice "github.com/leadkart/leadkart-go/internal/crm/service"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
)

// WireCrm wires the CRM module per ADR 0060. Reuses the same
// pgxpool + transactor as Identity / Platform — single DB,
// schema-per-module per ADR 0001.
func WireCrm(deps Deps) crmapp.Application {
	pool, tx := deps.Pool, deps.Tx
	return crmservice.NewApplication(pool, tx, deps.Now, crmservice.Neighbours{
		// the team tier of the lead scope walks the reporting tree (ADR 0075, 0076); the same
		// reader names who has left and who stands in for them
		Team:        NewProductionHierarchyReader(tx),
		Owners:      bridges.NewOwnerDirectory(tx),
		HeldRows:    deps.HeldRows,
		Members:     bridges.NewMemberNames(tx),
		BusinessDay: bridges.CrmBusinessDay{Policy: ordersadapters.NewPolicyReplicaRepository(pool, tx)},
		History: bridges.LeadHistory{Feed: identityquery.NewListAuditEventsByTenantHandler(
			identityadapters.NewAuditReaderPG(pool, tx), identityquery.WithActors(identityadapters.NewActorDirectoryPG(pool, tx)))},
	})
}
