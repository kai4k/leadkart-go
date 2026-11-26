package query

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ListClosedLeadRemindersQuery selects a lead's closed (sent or cancelled) reminders, newest closed
// first, one page. Who may read them is the lead's scope, checked by the caller before this runs,
// like the lead's other history reads.
type ListClosedLeadRemindersQuery struct {
	TenantID tenant.ID
	LeadID   crmlead.ID
	Cursor   pagination.Cursor
	PageSize int
}

// ListClosedLeadRemindersHandler runs the closed-reminders read of the lead page.
type ListClosedLeadRemindersHandler struct {
	closed reminder.ClosedLister
}

// NewListClosedLeadRemindersHandler wires the handler.
func NewListClosedLeadRemindersHandler(closed reminder.ClosedLister) ListClosedLeadRemindersHandler {
	if closed == nil {
		panic("query: NewListClosedLeadRemindersHandler reader required")
	}
	return ListClosedLeadRemindersHandler{closed: closed}
}

// Handle returns one page of the lead's closed reminders, projected to read-model views.
func (h ListClosedLeadRemindersHandler) Handle(ctx context.Context, q ListClosedLeadRemindersQuery) (pagination.Page[ReminderView], error) {
	if q.TenantID.IsZero() || q.LeadID.IsZero() {
		return pagination.Page[ReminderView]{}, errors.New("crm list_closed_lead_reminders: tenant and lead id required")
	}
	page, err := h.closed.ListClosedByLead(ctx, q.TenantID, q.LeadID, q.Cursor, pagination.ClampPageSize(q.PageSize))
	if err != nil {
		return pagination.Page[ReminderView]{}, fmt.Errorf("crm list_closed_lead_reminders: %w", err)
	}
	views := make([]ReminderView, 0, len(page.Items))
	for _, r := range page.Items {
		views = append(views, reminderToView(r))
	}
	return pagination.Page[ReminderView]{Items: views, HasMore: page.HasMore, NextCursor: page.NextCursor}, nil
}
