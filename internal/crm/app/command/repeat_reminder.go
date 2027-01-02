package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
)

// RepeatReminderCommand makes a pending system reminder due again.
type RepeatReminderCommand struct {
	TenantID                tenancy.ID
	ReminderID              reminder.ID
	ResponsibleMembershipID string // the stand-in while the assignee has left, else empty
	Notes                   string
}

// RepeatReminderHandler runs [RepeatReminderCommand].
type RepeatReminderHandler struct {
	reminders reminder.Repository
	now       func() time.Time
}

// NewRepeatReminderHandler wires the handler.
func NewRepeatReminderHandler(reminders reminder.Repository, now func() time.Time) RepeatReminderHandler {
	if reminders == nil || now == nil {
		panic("command: NewRepeatReminderHandler reminders and now required")
	}
	return RepeatReminderHandler{reminders: reminders, now: now}
}

// Handle makes the reminder due again. One that was sent or cancelled meanwhile is left as it is.
func (h RepeatReminderHandler) Handle(ctx context.Context, cmd RepeatReminderCommand) error {
	err := h.reminders.UpdateByID(ctx, cmd.TenantID, cmd.ReminderID, func(r *reminder.Reminder) (bool, error) {
		if r.State().IsTerminal() {
			return false, nil
		}
		return true, r.Repeat(cmd.Notes, cmd.ResponsibleMembershipID, h.now())
	})
	if err != nil {
		return fmt.Errorf("crm repeat reminder %s: %w", cmd.ReminderID, err)
	}
	return nil
}
