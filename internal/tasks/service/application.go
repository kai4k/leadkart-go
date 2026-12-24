// Package service builds the Tasks module: what the hosts run and what the component tests drive
// (ADR 0062). The host passes the neighbours' bridges, a test passes fakes.
package service

import (
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/tasks/adapters"
	"github.com/leadkart/leadkart-go/internal/tasks/app"
	"github.com/leadkart/leadkart-go/internal/tasks/app/command"
	"github.com/leadkart/leadkart-go/internal/tasks/app/query"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// Neighbours is what Tasks asks of other modules.
type Neighbours struct {
	Members command.MembershipReader
	Team    command.TeamReader
	// Perms is asked only by the leaver's handover.
	Perms command.TaskWorkAuthorizer
}

func newWorkItemID() workitem.ID { return workitem.ID(ids.NewV7().String()) }

func newBatchID() string { return ids.NewV7().String() }

// NewApplication wires the Tasks commands and queries.
func NewApplication(pool *pgxpool.Pool, tx *pg.Transactor, n Neighbours, now func() time.Time) app.Application {
	repo := adapters.NewWorkItemRepository(pool, tx)
	reassign := command.NewReassignWorkItemHandler(repo, n.Members, now)
	return app.Application{
		Team: n.Team,
		Commands: app.Commands{
			CreateWorkItem:       command.NewCreateWorkItemHandler(repo, n.Members, now, newWorkItemID),
			StartWorkItem:        command.NewStartWorkItemHandler(repo, now),
			CompleteWorkItem:     command.NewCompleteWorkItemHandler(repo, now),
			CancelWorkItem:       command.NewCancelWorkItemHandler(repo, now),
			ReassignWorkItem:     reassign,
			BulkReassign:         command.NewBulkReassignWorkItemsHandler(reassign, repo, newBatchID),
			MarkOverdue:          command.NewMarkOverdueHandler(repo, now),
			AutoCompleteBySource: command.NewAutoCompleteBySourceHandler(repo, now),
		},
		Queries: app.Queries{
			GetWorkItem:     query.NewGetWorkItemHandler(repo),
			ListWorkItems:   query.NewListWorkItemsHandler(repo),
			Dashboard:       query.NewDashboardHandler(repo, now),
			HandoverSummary: query.NewHandoverSummaryHandler(repo),
			ListAssignments: query.NewListAssignmentsHandler(adapters.NewAssignmentHistoryPG(pool, tx)),
		},
	}
}
