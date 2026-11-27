// home_wiring.go — the composition root of the Home summary (web contract A-1): it
// hands the Home the facts each module states about its own data and the two lead-scope
// sources (the reporting tree, the lead assignments) every scoped read shares.
package main

import (
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	dispatchadapters "github.com/leadkart/leadkart-go/internal/dispatch/adapters"
	homequery "github.com/leadkart/leadkart-go/internal/home/app/query"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
)

// homeWiring is what newServer needs to serve the Home summary.
type homeWiring struct {
	handler homequery.SummaryHandler
	team    leadscope.TeamReader
}

func buildHomeApp(pool *pgxpool.Pool, now func() time.Time) homeWiring {
	tx := pg.NewTransactor(pool)
	return homeWiring{
		handler: homequery.NewSummaryHandler(homequery.Deps{
			Orders:    ordersadapters.NewHomeFacts(pool, tx),
			Leads:     crmadapters.NewHomeFacts(pool, tx),
			Companies: bridges.CompanyName{Tenants: identityadapters.NewTenantRepository(pool, tx)},
			Assigned:  newCrmLeadAssignments(pool, tx),
			Reminders: crmadapters.NewHomeFacts(pool, tx),
			Identity:  identityadapters.NewHomeFacts(pool, tx),
			// A consignment note follows its order's lead scope (ADR 0076 N-9, review RG1-C2):
			// the orders of the scope's leads come from Orders through the same bridge the
			// dispatch list uses.
			Dispatch:  dispatchadapters.NewHomeFacts(pool, tx, ordersOfLeads{tx: tx}),
			Inventory: inventoryadapters.NewHomeFacts(pool, tx),
			Now:       now,
		}),
		team: newProductionHierarchyReader(tx),
	}
}
