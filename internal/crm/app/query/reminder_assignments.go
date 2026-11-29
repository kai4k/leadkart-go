package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ReminderAssignmentView is one row of a lead's reminder-move history (ADR 0076 W7): a pending
// reminder followed its lead from one assignee to the next. Membership ids only; a member who has
// left stays on the row.
type ReminderAssignmentView struct {
	ID               string
	ReminderID       string
	LeadID           string
	PreviousAssignee string
	Assignee         string
	AssignedBy       string // "" when platform staff made the move
	BySupport        bool   // platform staff made the move (ADR 0077)
	Reason           string
	BatchID          string
	AssignedAt       time.Time
}

// ListReminderAssignmentsQuery selects a lead's reminder moves, newest first, one page. Who may read
// them is the lead's scope, checked by the caller before this runs.
type ListReminderAssignmentsQuery struct {
	TenantID tenant.ID
	LeadID   crmlead.ID
	Cursor   pagination.Cursor
	PageSize int
}

// ListReminderAssignmentsHandler runs the reminder-move read.
type ListReminderAssignmentsHandler struct {
	history reminder.AssignmentLister
}

// NewListReminderAssignmentsHandler wires the handler.
func NewListReminderAssignmentsHandler(history reminder.AssignmentLister) ListReminderAssignmentsHandler {
	if history == nil {
		panic("query: NewListReminderAssignmentsHandler history required")
	}
	return ListReminderAssignmentsHandler{history: history}
}

// Handle returns one page of the lead's reminder moves, newest first.
func (h ListReminderAssignmentsHandler) Handle(ctx context.Context, q ListReminderAssignmentsQuery) (pagination.Page[ReminderAssignmentView], error) {
	if q.TenantID.IsZero() || q.LeadID.IsZero() {
		return pagination.Page[ReminderAssignmentView]{}, errors.New("crm list_reminder_assignments: tenant and lead id required")
	}
	page, err := h.history.ListByLead(ctx, q.TenantID, q.LeadID, q.Cursor, pagination.ClampPageSize(q.PageSize))
	if err != nil {
		return pagination.Page[ReminderAssignmentView]{}, fmt.Errorf("crm list_reminder_assignments: %w", err)
	}
	views := make([]ReminderAssignmentView, 0, len(page.Items))
	for _, a := range page.Items {
		views = append(views, ReminderAssignmentView{
			ID: a.ID, ReminderID: a.ReminderID.String(), LeadID: a.LeadID.String(),
			PreviousAssignee: a.PreviousAssignee, Assignee: a.Assignee, AssignedBy: a.AssignedBy, BySupport: a.BySupport,
			Reason: a.Reason, BatchID: a.BatchID, AssignedAt: a.At,
		})
	}
	return pagination.Page[ReminderAssignmentView]{Items: views, HasMore: page.HasMore, NextCursor: page.NextCursor}, nil
}
