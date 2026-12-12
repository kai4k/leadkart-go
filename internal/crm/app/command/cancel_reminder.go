package command

import (
	"context"
	"errors"
	"time"

	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// CancelReminderCommand carries a cancellation request. Reason is
// REQUIRED (audit doctrine).
//
// TenantID is the caller's tenant scope (TDL canon per ADR 0062).
type CancelReminderCommand struct {
	TenantID                tenant.ID
	ReminderID              reminder.ID
	CancelledByMembershipID string
	Reason                  string
	// OnlyAssignedTo, when set, limits the command to reminders on leads assigned
	// to one of these memberships (ADR 0076 V6: a reminder follows its lead): any
	// other reminder does not exist for the caller (ErrReminderNotFound). nil
	// means unrestricted.
	OnlyAssignedTo []string
}

// CancelReminderHandler runs the cancel flow.
type CancelReminderHandler struct {
	reminders reminder.Repository
	leads     crmlead.Repository
	now       func() time.Time
}

// NewCancelReminderHandler wires the handler.
func NewCancelReminderHandler(reminders reminder.Repository, leads crmlead.Repository, now func() time.Time) CancelReminderHandler {
	if reminders == nil {
		panic("command: NewCancelReminderHandler reminders repository required")
	}
	if leads == nil {
		panic("command: NewCancelReminderHandler leads repository required")
	}
	if now == nil {
		panic("command: NewCancelReminderHandler now required")
	}
	return CancelReminderHandler{reminders: reminders, leads: leads, now: now}
}

// Handle cancels the reminder. Returns [ErrReminderNotFound] /
// [ErrReminderTerminal] / [reminder.ErrInvalid] on the respective
// failures.
func (h CancelReminderHandler) Handle(ctx context.Context, cmd CancelReminderCommand) error {
	if cmd.TenantID.IsZero() {
		return errors.New("crm cancel_reminder: tenant id required")
	}
	if cmd.ReminderID.IsZero() {
		return errors.New("crm cancel_reminder: reminder id required")
	}
	if cmd.CancelledByMembershipID == "" {
		return errors.New("crm cancel_reminder: cancelled-by membership id required")
	}
	// a blank reason is refused by the domain (reminder.ErrInvalid), after the scope check: a reminder
	// outside the caller's scope is not found whatever else is wrong (ADR 0076 W2)
	now := h.now()
	if err := reminderInLeadScope(ctx, h.reminders, h.leads, cmd.TenantID, cmd.ReminderID, cmd.OnlyAssignedTo); err != nil {
		return mapReminderError(err)
	}
	err := h.reminders.UpdateByID(ctx, cmd.TenantID, cmd.ReminderID, func(r *reminder.Reminder) (bool, error) {
		if err := r.Cancel(cmd.CancelledByMembershipID, cmd.Reason, now); err != nil {
			return false, err
		}
		return true, nil
	})
	return mapReminderError(err)
}
