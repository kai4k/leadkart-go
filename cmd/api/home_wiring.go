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
	homeports "github.com/leadkart/leadkart-go/internal/home/ports"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
	identitycommand "github.com/leadkart/leadkart-go/internal/identity/app/command"
	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
)

// homeWiring is what newServer needs to serve the Home summary.
type homeWiring struct {
	handler   homequery.SummaryHandler
	team      leadscope.TeamReader
	approvals homeports.ApprovalsFor
}

func buildHomeApp(pool *pgxpool.Pool, now func() time.Time) homeWiring {
	tx := pg.NewTransactor(pool)
	identityFacts := identityadapters.NewHomeFacts(pool, tx)
	// The caller's approver queue, exactly the one GET /permission-requests?role=approver reads
	// (review RG1-I2): the same handler over the same repositories.
	approverQueue := identitycommand.NewListDecidablePermissionRequestsHandler(tx,
		identityadapters.NewPermissionRequestRepository(pool, tx), identityadapters.NewMembershipRepository(pool, tx),
		identityadapters.NewRoleRepository(pool, tx), identityadapters.NewPersonRepository(pool, tx), now)
	return homeWiring{
		approvals: homeApprovals{queue: approverQueue, names: identityFacts}.For,
		handler: homequery.NewSummaryHandler(homequery.Deps{
			Orders:    ordersadapters.NewHomeFacts(pool, tx),
			Leads:     crmadapters.NewLeadDirectory(pool, tx),
			Companies: bridges.CompanyName{Tenants: identityadapters.NewTenantRepository(pool, tx)},
			Assigned:  newCrmLeadAssignments(pool, tx),
			Reminders: crmadapters.NewHomeFacts(pool, tx),
			Identity:  identityFacts,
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
