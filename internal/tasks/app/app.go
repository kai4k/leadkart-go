// Package app holds the Tasks module Application facade: an Application{Commands, Queries} struct of
// concrete handlers (TDL Wild Workouts layout) that the HTTP ports and the subscribers call.
package app

import (
	"github.com/leadkart/leadkart-go/internal/tasks/app/command"
	"github.com/leadkart/leadkart-go/internal/tasks/app/query"
)

// Application is the Tasks facade. Every external port (HTTP,
// subscribers, jobs) takes an Application and dispatches directly
// into its handler fields. Mirror of crm/app.Application.
type Application struct {
	// Team answers who is under a member in the reporting tree, for the team tier of the
	// work-item scope (tasks.work_items.read_team, ADR 0076) and for the task target rule. Bound at the composition root;
	// nil is fine where no caller can hold the team permission.
	Team     command.ReportingTree
	Commands Commands
	Queries  Queries
}

// Commands aggregates all Tasks command handlers.
type Commands struct {
	CreateWorkItem       command.CreateWorkItemHandler
	StartWorkItem        command.StartWorkItemHandler
	CompleteWorkItem     command.CompleteWorkItemHandler
	CancelWorkItem       command.CancelWorkItemHandler
	ReassignWorkItem     command.ReassignWorkItemHandler
	BulkReassign         command.BulkReassignWorkItemsHandler
	MarkOverdue          command.MarkOverdueHandler
	AutoCompleteBySource command.AutoCompleteBySourceHandler
	SubmitWorkItem       command.SubmitWorkItemHandler
	ApproveWorkItem      command.ApproveWorkItemHandler
	ReturnWorkItem       command.ReturnWorkItemHandler
	MarkReminded         command.MarkRemindedHandler
	CreateSeries         command.CreateSeriesHandler
	ChangeSeries         command.ChangeSeriesHandler
	SetSeriesActive      command.SetSeriesActiveHandler
}

// Queries aggregates all Tasks query handlers.
type Queries struct {
	GetWorkItem   query.GetWorkItemHandler
	ListWorkItems query.ListWorkItemsHandler
	Dashboard     query.DashboardHandler
	// HandoverSummary answers what one member holds, for the leaver's handover (ADR 0076).
	HandoverSummary query.HandoverSummaryHandler
	// CountToReview and CountsByAssignee feed the dashboards of other modules.
	CountToReview    query.CountToReviewHandler
	CountsByAssignee query.CountsByAssigneeHandler
	// ListReviews answers a task's review history.
	ListReviews query.ListReviewsHandler
	// Series answers the recurring tasks.
	GetSeries  query.GetSeriesHandler
	ListSeries query.ListSeriesHandler
	// ListAssignments answers a task's reassignment history (ADR 0076 A1).
	ListAssignments query.ListAssignmentsHandler
}
