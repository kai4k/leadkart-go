package command

import (
	"context"
	"errors"
	"time"

	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrReminderNotPending surfaces when a reschedule targets a sent or cancelled reminder: its history stays as it was.
var ErrReminderNotPending = errors.New("crm: reminder is not pending")

// RescheduleReminderCommand moves a pending reminder to a later time.
type RescheduleReminderCommand struct {
	TenantID                  tenant.ID
	ReminderID                reminder.ID
	RescheduledByMembershipID string
	DueAt                     time.Time
	Notes                     *string // nil keeps the note
	// OnlyAssignedTo limits the command to reminders on leads assigned to one of these memberships (ADR 0076 V6):
	// any other reminder does not exist for the caller. nil means unrestricted.
	OnlyAssignedTo []string
}

// RescheduleReminderHandler runs the reschedule flow.
type RescheduleReminderHandler struct {
	reminders reminder.Repository
	leads     crmlead.Repository
	now       func() time.Time
}

// NewRescheduleReminderHandler wires the handler.
func NewRescheduleReminderHandler(reminders reminder.Repository, leads crmlead.Repository, now func() time.Time) RescheduleReminderHandler {
	if reminders == nil || leads == nil || now == nil {
		panic("command: NewRescheduleReminderHandler reminders, leads and now required")
	}
	return RescheduleReminderHandler{reminders: reminders, leads: leads, now: now}
}

// Handle reschedules the reminder: [ErrReminderNotFound] first (outside the caller's scope is not found whatever else
// is wrong, ADR 0075), then [ErrReminderNotPending], [reminder.ErrDueInPast] and [reminder.ErrInvalid].
func (h RescheduleReminderHandler) Handle(ctx context.Context, cmd RescheduleReminderCommand) error {
	if cmd.TenantID.IsZero() {
		return errors.New("crm reschedule_reminder: tenant id required")
	}
	if cmd.ReminderID.IsZero() {
		return errors.New("crm reschedule_reminder: reminder id required")
	}
	if cmd.RescheduledByMembershipID == "" {
		return errors.New("crm reschedule_reminder: rescheduled-by membership id required")
	}
	now := h.now()
	if err := reminderInLeadScope(ctx, h.reminders, h.leads, cmd.TenantID, cmd.ReminderID, cmd.OnlyAssignedTo); err != nil {
		return mapReminderError(err)
	}
	err := h.reminders.UpdateByID(ctx, cmd.TenantID, cmd.ReminderID, func(r *reminder.Reminder) (bool, error) {
		if err := r.Reschedule(cmd.DueAt, cmd.Notes, cmd.RescheduledByMembershipID, now); err != nil {
			return false, err
		}
		return true, nil
	})
	return mapReminderError(err)
}
