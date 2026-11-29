package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// ListAssignmentsQuery selects one task's reassignment history, newest first (ADR 0076 A1). Who may
// read it is the task's scope, checked by the caller before this runs.
type ListAssignmentsQuery struct {
	TenantID   tenant.ID
	WorkItemID workitem.ID
	Cursor     pagination.Cursor
	PageSize   int
}

// AssignmentView is one row of a task's reassignment history: membership ids only.
type AssignmentView struct {
	ID               string
	WorkItemID       string
	PreviousAssignee string // "" when the task had no holder on record
	Assignee         string
	AssignedBy       string // "" when platform staff made the move
	BySupport        bool   // platform staff made the move (ADR 0077)
	Reason           string
	BatchID          string // set when a bulk transfer or a lead reassignment moved the task
	AssignedAt       time.Time
}

// ListAssignmentsHandler runs the reassignment-history read. Rows name membership ids and are never
// filtered by who is active now: what a person did stays visible after they leave.
type ListAssignmentsHandler struct {
	history workitem.AssignmentLister
}

// NewListAssignmentsHandler wires the handler.
func NewListAssignmentsHandler(history workitem.AssignmentLister) ListAssignmentsHandler {
	if history == nil {
		panic("query: NewListAssignmentsHandler history required")
	}
	return ListAssignmentsHandler{history: history}
}

// Handle returns one page of the task's history.
func (h ListAssignmentsHandler) Handle(ctx context.Context, q ListAssignmentsQuery) (pagination.Page[AssignmentView], error) {
	if q.TenantID.IsZero() || q.WorkItemID.IsZero() {
		return pagination.Page[AssignmentView]{}, errors.New("tasks list_assignments: tenant and work item id required")
	}
	page, err := h.history.ListByWorkItem(ctx, q.TenantID, q.WorkItemID, q.Cursor, pagination.ClampPageSize(q.PageSize))
	if err != nil {
		return pagination.Page[AssignmentView]{}, fmt.Errorf("tasks list_assignments: %w", err)
	}
	views := make([]AssignmentView, 0, len(page.Items))
	for _, a := range page.Items {
		views = append(views, AssignmentView{
			ID: a.ID, WorkItemID: a.WorkItemID.String(), PreviousAssignee: a.PreviousAssignee, Assignee: a.Assignee,
			AssignedBy: a.AssignedBy, BySupport: a.BySupport, Reason: a.Reason, BatchID: a.BatchID, AssignedAt: a.At,
		})
	}
	return pagination.Page[AssignmentView]{Items: views, HasMore: page.HasMore, NextCursor: page.NextCursor}, nil
}
