// wire_tasks.go — the composition root of the Tasks module (BRD §6.8).

package main

import (
	"github.com/leadkart/leadkart-go/internal/common/ids"

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"

	tasksadapters "github.com/leadkart/leadkart-go/internal/tasks/adapters"
	tasksapp "github.com/leadkart/leadkart-go/internal/tasks/app"
	taskscommand "github.com/leadkart/leadkart-go/internal/tasks/app/command"
	tasksquery "github.com/leadkart/leadkart-go/internal/tasks/app/query"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// ----- Tasks wiring ----------------------------------------------------------

// wireTasks wires the Tasks module per BRD §6.8 (Phase C.2). Shares
// the pool + transactor with Identity / Platform / CRM. MembershipReader
// binds to the identity-side composition-root adapter declared in
// tasks_hierarchy_bridge.go; the work-item scope reads the shared reporting-tree reader.
func wireTasks(deps hostDeps) tasksapp.Application {
	pool, tx, now := deps.Pool, deps.Tx, deps.Now

	repo := tasksadapters.NewWorkItemRepository(pool, tx)
	tree := newProductionHierarchyReader(tx)
	members := bridges.TaskMembers{Directory: tree}
	newWorkItemID := func() workitem.ID { return workitem.ID(ids.NewV7().String()) }
	reassign := taskscommand.NewReassignWorkItemHandler(repo, members, now)

	return tasksapp.Application{
		// the team tier of the work-item scope walks the reporting tree (ADR 0076 section 2.3)
		Team: tree,
		Commands: tasksapp.Commands{
			CreateWorkItem:        taskscommand.NewCreateWorkItemHandler(repo, members, now, newWorkItemID),
			StartWorkItem:         taskscommand.NewStartWorkItemHandler(repo, now),
			CompleteWorkItem:      taskscommand.NewCompleteWorkItemHandler(repo, now),
			CancelWorkItem:        taskscommand.NewCancelWorkItemHandler(repo, now),
			ReassignWorkItem:      reassign,
			BulkReassign:          taskscommand.NewBulkReassignWorkItemsHandler(reassign, repo, func() string { return ids.NewV7().String() }),
			MarkOverdue:           taskscommand.NewMarkOverdueHandler(repo, now),
			AutoCreateFromCallLog: taskscommand.NewAutoCreateFromCallLogHandler(repo, now, newWorkItemID),
			AutoCreateFollowUp:    taskscommand.NewAutoCreateFollowUpHandler(repo, now, newWorkItemID),
			AutoCompleteBySource:  taskscommand.NewAutoCompleteBySourceHandler(repo, now),
		},
		Queries: tasksapp.Queries{
			GetWorkItem:   tasksquery.NewGetWorkItemHandler(repo),
			ListWorkItems: tasksquery.NewListWorkItemsHandler(repo),
			Dashboard:     tasksquery.NewDashboardHandler(repo, now),

			HandoverSummary: tasksquery.NewHandoverSummaryHandler(repo),
			ListAssignments: tasksquery.NewListAssignmentsHandler(tasksadapters.NewAssignmentHistoryPG(pool, tx)),
		},
	}
}
