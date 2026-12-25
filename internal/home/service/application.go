// Package service builds the Home's application: what each module states about its own data comes in
// through [Neighbours], the Home's own query interfaces. The host passes the real adapters and bridges,
// the component tests pass fakes (ADR 0062).
package service

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/home/app/command"
	"github.com/leadkart/leadkart-go/internal/home/app/query"
	"github.com/leadkart/leadkart-go/internal/home/domain/memberlayout"
	"github.com/leadkart/leadkart-go/internal/home/ports"
)

// Neighbours is everything the Home reads; it owns no data of its own.
type Neighbours struct {
	Orders    query.OrdersFacts
	Leads     query.ContactReader
	Companies query.CompanyNamer
	Assigned  query.LeadSource
	Dispatch  query.DispatchReader
	Inventory query.InventoryFacts
	Reminders query.ReminderReader
	Identity  query.IdentityReader
	Targets   query.TargetCounter
	Team      query.TeamReader
	People    query.PeopleFacts
	Layouts   memberlayout.Repository
	// Board and Performance feed the opt-in manager widgets.
	Board       query.CRMBoard
	Performance query.Performance
	Tasks       query.TaskReviewCounter

	PermissionRequests query.PermissionRequestLister
	OrderApprovals     query.OrderApprovalLister
	EmailChanges       query.EmailChangeLister

	ProductGaps           query.CompletenessCounter // products and batches
	SupplierGaps          query.CompletenessCounter
	CustomerGaps          query.CompletenessCounter
	OpeningReceivableGaps query.CompletenessCounter // opening bills customers owe
	OpeningPayableGaps    query.CompletenessCounter // opening bills owed to suppliers
	ToFix                 query.ToFixCounter
	CompanyGaps           query.CompanyGapReader

	Now func() time.Time
}

// Application is what the Home's HTTP routes are served from.
type Application struct {
	Summary      query.SummaryHandler
	Team         query.TeamReader
	Approvals    query.ApprovalQueueHandler
	Completeness *query.CompletenessHandler
	Layouts      ports.Layouts
}

// NewApplication wires the Home's queries over its neighbours.
func NewApplication(n Neighbours) Application {
	completeness := query.NewCompletenessHandler(query.CompletenessDeps{
		// The kinds are answered in this order.
		Counters: []query.CompletenessCounter{n.ProductGaps, n.SupplierGaps, n.CustomerGaps, n.OpeningReceivableGaps, n.OpeningPayableGaps},
		ToFix:    n.ToFix,
		Company:  n.CompanyGaps,
	})
	return Application{
		Layouts: ports.Layouts{
			Get:   query.NewGetLayoutHandler(n.Layouts),
			Save:  command.NewSaveLayoutHandler(n.Layouts, n.Now),
			Reset: command.NewResetLayoutHandler(n.Layouts, n.Now),
		},
		Summary: query.NewSummaryHandler(query.Deps{
			Orders: n.Orders, Leads: n.Leads, Companies: n.Companies, Assigned: n.Assigned, Dispatch: n.Dispatch,
			Inventory: n.Inventory, Reminders: n.Reminders, Identity: n.Identity, Targets: n.Targets, People: n.People, Tasks: n.Tasks, Now: n.Now,
			Layouts: n.Layouts, Board: n.Board, Performance: n.Performance,
		}),
		Team:         n.Team,
		Approvals:    query.NewApprovalQueueHandler(n.PermissionRequests, n.OrderApprovals, n.EmailChanges, n.Identity),
		Completeness: &completeness,
	}
}
