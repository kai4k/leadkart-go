package app

import (
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/tasks/app/command"
	"github.com/leadkart/leadkart-go/internal/tasks/app/query"
)

// Application is the Tasks facade. Every external port (HTTP,
// subscribers, jobs) takes an Application and dispatches directly
// into its handler fields. Mirror of crm/app.Application.
type Application struct {
	// Team answers who is under a member in the reporting tree, for the team tier of the
	// work-item scope (tasks.work_items.read_team, ADR 0076). Bound at the composition root;
	// nil is fine where no caller can hold the team permission.
	Team     leadscope.TeamReader
	Commands Commands
	Queries  Queries
}

// Commands aggregates all Tasks command handlers.
type Commands struct {
	CreateWorkItem        command.CreateWorkItemHandler
	StartWorkItem         command.StartWorkItemHandler
	CompleteWorkItem      command.CompleteWorkItemHandler
	CancelWorkItem        command.CancelWorkItemHandler
	ReassignWorkItem      command.ReassignWorkItemHandler
	BulkReassign          command.BulkReassignWorkItemsHandler
	MarkOverdue           command.MarkOverdueHandler
	AutoCreateFromCallLog command.AutoCreateFromCallLogHandler
	AutoCreateFollowUp    command.AutoCreateFollowUpHandler
	AutoCompleteBySource  command.AutoCompleteBySourceHandler
}

// Queries aggregates all Tasks query handlers.
type Queries struct {
	GetWorkItem   query.GetWorkItemHandler
	ListWorkItems query.ListWorkItemsHandler
	Dashboard     query.DashboardHandler
	// HandoverSummary answers what one member holds, for the leaver's handover (ADR 0076).
	HandoverSummary query.HandoverSummaryHandler
	// ListAssignments answers a task's reassignment history (ADR 0076 A1).
	ListAssignments query.ListAssignmentsHandler
}
