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
	"github.com/leadkart/leadkart-go/internal/tasks/domain/taskseries"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// Neighbours is what Tasks asks of other modules.
type Neighbours struct {
	Members command.MembershipReader
	Team    command.ReportingTree
	// Perms is asked only by the leaver's handover.
	Perms command.TaskWorkAuthorizer
	// Offsets decides a company's business day for recurring tasks.
	Offsets command.CompanyOffsetReader
}

func newWorkItemID() workitem.ID { return workitem.ID(ids.NewV7().String()) }

func newSeriesID() taskseries.ID { return taskseries.ID(ids.NewV7().String()) }

func newBatchID() string { return ids.NewV7().String() }

// NewApplication wires the Tasks commands and queries.
func NewApplication(pool *pgxpool.Pool, tx *pg.Transactor, n Neighbours, now func() time.Time) app.Application {
	repo := adapters.NewWorkItemRepository(pool, tx)
	reassign := command.NewReassignWorkItemHandler(repo, n.Members, now)
	seriesRepo := adapters.NewTaskSeriesRepository(pool, tx)
	series := command.SeriesDeps{Repo: seriesRepo, Members: n.Members, Offsets: n.Offsets, Now: now}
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
			SubmitWorkItem:       command.NewSubmitWorkItemHandler(repo, now),
			ApproveWorkItem:      command.NewApproveWorkItemHandler(repo, now),
			ReturnWorkItem:       command.NewReturnWorkItemHandler(repo, now),
			MarkReminded:         command.NewMarkRemindedHandler(repo, now),
			CreateSeries:         command.NewCreateSeriesHandler(series, newSeriesID),
			ChangeSeries:         command.NewChangeSeriesHandler(series),
			SetSeriesActive:      command.NewSetSeriesActiveHandler(series),
		},
		Queries: app.Queries{
			ListReviews:      query.NewListReviewsHandler(repo),
			GetWorkItem:      query.NewGetWorkItemHandler(repo),
			ListWorkItems:    query.NewListWorkItemsHandler(repo),
			Dashboard:        query.NewDashboardHandler(repo, now),
			HandoverSummary:  query.NewHandoverSummaryHandler(repo),
			CountToReview:    query.NewCountToReviewHandler(repo),
			CountsByAssignee: query.NewCountsByAssigneeHandler(repo),
			GetSeries:        query.NewGetSeriesHandler(seriesRepo),
			ListSeries:       query.NewListSeriesHandler(seriesRepo),
			ListAssignments:  query.NewListAssignmentsHandler(adapters.NewAssignmentHistoryPG(pool, tx)),
		},
	}
}
