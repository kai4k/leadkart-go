// home_wiring.go — the composition root of the Home summary (web contract A-1) and of GET
// /data-completeness (workbook importer Task 12): it hands the Home the facts each module states
// about its own data and the two lead-scope sources (the reporting tree, the lead assignments)
// every scoped read shares.
package main

import (
	"context"

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	dispatchadapters "github.com/leadkart/leadkart-go/internal/dispatch/adapters"
	homequery "github.com/leadkart/leadkart-go/internal/home/app/query"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
	identitycommand "github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	importsadapters "github.com/leadkart/leadkart-go/internal/imports/adapters"
	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	ordersquery "github.com/leadkart/leadkart-go/internal/orders/app/query"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
	purchaseadapters "github.com/leadkart/leadkart-go/internal/purchase/adapters"
)

// homeWiring is what newServer needs to serve the Home summary.
type homeWiring struct {
	handler   homequery.SummaryHandler
	team      homequery.TeamReader
	approvals *homequery.ApprovalQueueHandler
	// completeness answers GET /data-completeness (workbook importer Task 12): each module counts its own
	// records' gaps; Identity's tenant states the company's.
	completeness *homequery.CompletenessHandler
}

func wireHome(deps hostDeps) homeWiring {
	pool, tx, now := deps.Pool, deps.Tx, deps.Now
	identityFacts := identityadapters.NewHomeFacts(pool, tx)
	// The caller's approver queue under the rules of GET /permission-requests?role=approver
	// (review RG1-I2), read as one bounded window (review FG-I1): the same facts and policy over
	// the same repositories.
	approverQueue := identitycommand.NewOldestDecidablePermissionRequestsHandler(tx,
		identityadapters.NewPermissionRequestRepository(pool, tx), identityadapters.NewMembershipRepository(pool, tx),
		identityadapters.NewRoleRepository(pool, tx), identityadapters.NewPersonRepository(pool, tx), now)
	// The email-change requests the caller may decide (ADR 0078, review ACR-I4), under the rules
	// of GET /email-change-requests?role=approver: the same handler over the same repositories.
	memberships, roles, persons := identityadapters.NewMembershipRepository(pool, tx), identityadapters.NewRoleRepository(pool, tx), identityadapters.NewPersonRepository(pool, tx)
	lock := identityadapters.NewAuthorityLockPG()
	logins := identityadapters.NewLoginRepository(pool, tx)
	emailChanges := identitycommand.NewEmailChangeRequestHandlers(
		identitycommand.NewPersonChangeGuard(tx, lock, memberships, roles, persons, logins, now), tx, lock, memberships, roles, persons, logins,
		identityadapters.NewRefreshTokenFamilyRepository(pool, tx), identityadapters.NewEmailChangeRequestRepository(pool, tx), now,
		func() emailchange.ID { return emailchange.ID(ids.NewV7().String()) }, func() person.ID { return person.ID(ids.NewV7().String()) })
	dataCompleteness := homequery.NewCompletenessHandler(homequery.CompletenessDeps{
		// The kinds are answered in this order: products and batches, suppliers, customers.
		Counters: []homequery.CompletenessCounter{
			inventoryadapters.NewCompletenessCounts(pool, tx), purchaseadapters.NewCompletenessCounts(pool, tx), crmadapters.NewCompletenessCounts(pool, tx),
		},
		ToFix:   importsadapters.NewToFixCounts(pool, tx),
		Company: bridges.CompanyGaps{Tenants: identityadapters.NewTenantRepository(pool, tx)},
	})
	approvals := homequery.NewApprovalQueueHandler(
		bridges.HomePermissionRequests{Queue: approverQueue},
		bridges.HomeOrderApprovals{Queue: ordersquery.NewOldestDecidableApprovalsHandler(wireOrdersApprovalReads(deps))},
		bridges.HomeEmailChanges{List: emailChanges.ListDecidable}, identityFacts)
	return homeWiring{
		approvals: &approvals,
		handler: homequery.NewSummaryHandler(homequery.Deps{
			Orders:    ordersadapters.NewHomeFacts(pool, tx),
			Leads:     crmadapters.NewLeadDirectory(pool, tx),
			Companies: bridges.CompanyName{Tenants: identityadapters.NewTenantRepository(pool, tx)},
			Assigned:  newCrmLeadAssignments(pool, tx),
			Reminders: crmadapters.NewHomeFacts(pool, tx),
			Identity:  identityFacts,
			// A consignment note follows its order's lead scope (ADR 0076 N-9, review RG1-C2) by
			// the customer lead it carries (RG2-I2), as the dispatch list does.
			Dispatch:  dispatchadapters.NewHomeFacts(pool, tx),
			Inventory: inventoryadapters.NewHomeFacts(pool, tx),
			// "targets to set" counts exactly the people the targets grid offers (Orders' count over
			// Identity's members and CRM's lead owners)
			Targets: homeTargets{count: ordersquery.NewCountTargetsToSetHandler(ordersadapters.NewTargetReader(pool, tx), newTargetPeople(pool, tx))},
			Now:     now,
		}),
		team:         newProductionHierarchyReader(tx),
		completeness: &dataCompleteness,
	}
}

// homeTargetReach is Orders' sales-target reach as the Home asks it: the Home's TeamReader port
// handed to Orders' rule, so the "targets to set" row counts exactly the members the grid offers.
func homeTargetReach(ctx context.Context, team homequery.TeamReader) (leadscope.Reach, error) {
	return ordersports.TargetReach(ctx, team)
}
