// home_wiring.go — the composition root of the Home summary (web contract A-1) and of GET
// /data-completeness (workbook importer Task 12): it hands the Home the facts each module states
// about its own data and the two lead-scope sources (the reporting tree, the lead assignments)
// every scoped read shares.
package host

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	dispatchadapters "github.com/leadkart/leadkart-go/internal/dispatch/adapters"
	homeadapters "github.com/leadkart/leadkart-go/internal/home/adapters"
	homequery "github.com/leadkart/leadkart-go/internal/home/app/query"
	homeservice "github.com/leadkart/leadkart-go/internal/home/service"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
	identitycommand "github.com/leadkart/leadkart-go/internal/identity/app/command"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	importsadapters "github.com/leadkart/leadkart-go/internal/imports/adapters"
	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	ordersquery "github.com/leadkart/leadkart-go/internal/orders/app/query"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
	peoplequery "github.com/leadkart/leadkart-go/internal/people/app/query"
	peopleports "github.com/leadkart/leadkart-go/internal/people/ports"
	purchaseadapters "github.com/leadkart/leadkart-go/internal/purchase/adapters"
)

// homeWiring is what newServer needs to serve the Home summary.
type homeWiring = homeservice.Application

// WireHome passes the Home its real neighbours.
func WireHome(deps Deps) homeWiring {
	pool, tx, now := deps.Pool, deps.Tx, deps.Now
	identityFacts := identityadapters.NewHomeFacts(pool, tx)
	// The caller's approver queue under the rules of GET /permission-requests?role=approver
	// (review RG1-I2), read as one bounded window (review FG-I1): the same facts and policy over
	// the same repositories.
	authorityReads := identitycommand.NewAuthorityReads(identityadapters.NewMembershipRepository(pool, tx),
		identityadapters.NewRoleRepository(pool, tx), identityadapters.NewPersonRepository(pool, tx))
	approverQueue := identityquery.NewOldestDecidablePermissionRequestsHandler(tx,
		identityadapters.NewPermissionRequestRepository(pool, tx), authorityReads, now)
	people := WirePeople(deps)
	analytics := WireAnalytics(deps)
	return homeservice.NewApplication(homeservice.Neighbours{
		Orders:    ordersadapters.NewHomeFacts(pool, tx),
		Leads:     crmadapters.NewLeadDirectory(pool, tx),
		Companies: bridges.NewCompanyName(tx),
		Assigned:  bridges.NewLeadAssignments(tx),
		Reminders: crmadapters.NewHomeFacts(pool, tx),
		Board:     crmadapters.NewHomeFacts(pool, tx),
		Performance: bridges.HomePerformance{
			Ranking: analytics.Queries.GetLeaderboard, Scorecards: analytics.Queries.GetScorecards,
		},
		Identity: identityFacts,
		// A consignment note follows its order's lead scope (ADR 0076 N-9, review RG1-C2) by
		// the customer lead it carries (RG2-I2), as the dispatch list does.
		Dispatch:  dispatchadapters.NewHomeFacts(pool, tx),
		Inventory: inventoryadapters.NewHomeFacts(pool, tx),
		// "targets to set" counts exactly the people the targets grid offers (Orders' count over
		// Identity's members and CRM's lead owners)
		Targets: bridges.NewHomeTargets(tx),
		Team:    NewProductionHierarchyReader(tx),
		People: bridges.HomePeople{
			Today: people.Queries.Today, Reports: people.Queries.Reports,
			Deciders: func(ctx context.Context, tid tenancy.ID) (peoplequery.Deciders, error) {
				return peopleports.Deciders(ctx, people, tid)
			},
		},
		Layouts: homeadapters.NewLayoutRepository(tx),
		Tasks:   bridges.PeopleTaskCounts{Review: WireTasks(deps).Queries.CountToReview},

		PermissionRequests: bridges.HomePermissionRequests{Queue: approverQueue},
		OrderApprovals:     bridges.HomeOrderApprovals{Queue: ordersquery.NewOldestDecidableApprovalsHandler(wireOrdersApprovalReads(deps))},
		EmailChanges:       bridges.HomeEmailChanges{List: identityquery.NewDecidableEmailChangeRequestsHandler(tx, identityadapters.NewEmailChangeRequestRepository(pool, tx), authorityReads, now)},

		ProductGaps:           inventoryadapters.NewCompletenessCounts(pool, tx),
		SupplierGaps:          purchaseadapters.NewCompletenessCounts(pool, tx),
		CustomerGaps:          crmadapters.NewCompletenessCounts(pool, tx),
		OpeningReceivableGaps: ordersadapters.NewCompletenessCounts(pool, tx),
		OpeningPayableGaps:    purchaseadapters.NewOpeningPayableCompletenessCounts(pool, tx),
		ToFix:                 importsadapters.NewToFixCounts(pool, tx),
		CompanyGaps:           bridges.NewCompanyGaps(tx),

		Now: now,
	})
}

// homeTargetReach is Orders' sales-target reach as the Home asks it: the Home's TeamReader port
// handed to Orders' rule, so the "targets to set" row counts exactly the members the grid offers.
func homeTargetReach(ctx context.Context, team homequery.TeamReader) (leadscope.Reach, error) {
	return ordersports.TargetReach(ctx, team)
}

// homeCallerAuthority is Identity's authority policy as the Home's caller reads it: whether the caller on
// ctx decides permission requests, and whether they decide email changes (manage sign-in credentials).
func homeCallerAuthority(ctx context.Context) (decidesPermissions, decidesEmailChanges bool) {
	actor := identityquery.AuthorityFrom(ctx)
	return actor.Valid() && actor.MayDecideAny(actor.TenantID()), actor.Valid() && actor.MayManageCredentialsIn(actor.TenantID()) == nil
}
