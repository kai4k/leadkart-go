package query

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrFollowUpNotFound is a reminder the company does not have or whose lead the caller may not see (the same answer).
var ErrFollowUpNotFound = errors.New("crm query: follow-up not found")

// GetFollowUpQuery names one reminder; OnlyAssignedTo is the caller's lead scope (nil = unrestricted).
type GetFollowUpQuery struct {
	TenantID       tenant.ID
	ReminderID     reminder.ID
	OnlyAssignedTo []string
}

// GetFollowUpHandler reads one reminder as a worklist row (its lead named): there is no single-reminder GET, so this
// is the answer of a write to a reminder (ADR 0074).
type GetFollowUpHandler struct {
	reminders ReminderLoader
	assignee  LeadAssigneeReader
	contacts  LeadContactReader
}

// NewGetFollowUpHandler wires the handler.
func NewGetFollowUpHandler(reminders ReminderLoader, assignee LeadAssigneeReader, contacts LeadContactReader) GetFollowUpHandler {
	if reminders == nil || assignee == nil || contacts == nil {
		panic("query: NewGetFollowUpHandler reminders, assignee and contacts readers required")
	}
	return GetFollowUpHandler{reminders: reminders, assignee: assignee, contacts: contacts}
}

// Handle returns the row, or [ErrFollowUpNotFound] when the reminder does not exist or its lead is outside the scope.
func (h GetFollowUpHandler) Handle(ctx context.Context, q GetFollowUpQuery) (ReminderView, error) {
	rem, err := h.reminders.GetByID(ctx, q.TenantID, q.ReminderID)
	if errors.Is(err, reminder.ErrNotFound) {
		return ReminderView{}, ErrFollowUpNotFound
	}
	if err != nil {
		return ReminderView{}, fmt.Errorf("crm get_follow_up: %w", err)
	}
	if q.OnlyAssignedTo != nil {
		owner, err := h.assignee.AssigneeOf(ctx, q.TenantID, rem.LeadID())
		if errors.Is(err, ErrLeadNotFound) || err == nil && !slices.Contains(q.OnlyAssignedTo, owner) {
			return ReminderView{}, ErrFollowUpNotFound
		}
		if err != nil {
			return ReminderView{}, fmt.Errorf("crm get_follow_up: lead owner: %w", err)
		}
	}
	views, err := followUpViews(ctx, h.contacts, q.TenantID, []*reminder.Reminder{rem})
	if err != nil {
		return ReminderView{}, err
	}
	return views[0], nil
}
