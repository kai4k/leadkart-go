package ports

import (
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
)

// ListSpecs are the tasks module's lists in the one list-key namespace (ADR 0089). Each spec is one unexported package
// var, answered as the same pointer on every call: the registry seals it at startup and the list's handler parses
// through it (listquery.Seal).
func ListSpecs() []*listquery.ListSpec {
	return []*listquery.ListSpec{workItemsSpec}
}

// workItemsSpec is GET /tasks/work-items: the caller's scope of the company's tasks, soonest due first, or newest
// first, or most urgent first (within a priority the latest due first: one walk has one direction). Filters: states,
// types, priorities, assignees or a team, a customer, open tasks, a batch, and the due date as business days
// (due_from, due_to) or instants (due_before, due_after).
var workItemsSpec = &listquery.ListSpec{
	Key:   pagination.ListTasksWorkItems,
	Route: "GET /api/v1/tasks/work-items",
	Sorts: []listquery.SortOption{
		{Sort: listquery.Sort{Key: "due", Dir: listquery.Asc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: "created", Dir: listquery.Desc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: "priority", Dir: listquery.Desc}, Kind: pagination.ValueTimeNum},
	},
	Filters:  []string{"state", "type", "priority", "assignee", "team", "lead_id", "open", "batch_id", "due_before", "due_after", "due_from", "due_to"},
	PageKeys: []string{"assignee", "team"},
}
