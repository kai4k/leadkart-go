package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// MarkReminderSentCommand carries a mark-sent request.
//
// TenantID is the caller's tenant scope (TDL canon per ADR 0062 — flows
// through as an explicit value, not via ctx-tenancy).
type MarkReminderSentCommand struct {
	TenantID             tenant.ID
	ReminderID           reminder.ID
	MarkedByMembershipID string
	// OnlyAssignedTo, when set, limits the command to reminders on leads assigned
	// to one of these memberships (ADR 0076 V6: a reminder follows its lead): any
	// other reminder does not exist for the caller (ErrReminderNotFound). nil
	// means unrestricted.
	OnlyAssignedTo []string
}

// MarkReminderSentHandler runs the mark-sent flow.
type MarkReminderSentHandler struct {
	reminders reminder.Repository
	leads     crmlead.Repository
	now       func() time.Time
}

// NewMarkReminderSentHandler wires the handler. `now` is the injected
// wall-clock (Pure Domain canon — ADR 0047); nil → time.Now.
func NewMarkReminderSentHandler(reminders reminder.Repository, leads crmlead.Repository, now func() time.Time) MarkReminderSentHandler {
	if reminders == nil {
		panic("command: NewMarkReminderSentHandler reminders repository required")
	}
	if leads == nil {
		panic("command: NewMarkReminderSentHandler leads repository required")
	}
	if now == nil {
		panic("command: NewMarkReminderSentHandler now required")
	}
	return MarkReminderSentHandler{reminders: reminders, leads: leads, now: now}
}

// Handle marks the reminder sent. Returns [ErrReminderNotFound] when
// the row doesn't exist in the caller's tenant; [ErrReminderTerminal]
// when the reminder is already in a terminal state.
func (h MarkReminderSentHandler) Handle(ctx context.Context, cmd MarkReminderSentCommand) error {
	if cmd.TenantID.IsZero() {
		return errors.New("crm mark_reminder_sent: tenant id required")
	}
	if cmd.ReminderID.IsZero() {
		return errors.New("crm mark_reminder_sent: reminder id required")
	}
	if cmd.MarkedByMembershipID == "" {
		return errors.New("crm mark_reminder_sent: marked-by membership id required")
	}
	now := h.now()
	if err := reminderInLeadScope(ctx, h.reminders, h.leads, cmd.TenantID, cmd.ReminderID, cmd.OnlyAssignedTo); err != nil {
		return mapReminderError(err)
	}
	err := h.reminders.UpdateByID(ctx, cmd.TenantID, cmd.ReminderID, func(r *reminder.Reminder) (bool, error) {
		if err := r.MarkSent(cmd.MarkedByMembershipID, now); err != nil {
			return false, err
		}
		return true, nil
	})
	return mapReminderError(err)
}

// reminderInLeadScope is the one access rule for a reminder (ADR 0076 V6): it is visible exactly
// when its LEAD is, so the caller's OnlyAssignedTo must name the lead's current assignee, whoever
// the reminder reminds. A reminder outside the scope is [reminder.ErrNotFound]. nil is
// unrestricted and reads nothing beyond the reminder.
func reminderInLeadScope(ctx context.Context, reminders reminder.Repository, leads crmlead.Repository, tenantID tenant.ID, id reminder.ID, onlyAssignedTo []string) error {
	rem, err := reminders.GetByID(ctx, tenantID, id)
	if err != nil {
		return err
	}
	if onlyAssignedTo == nil {
		return nil
	}
	lead, err := leads.GetByID(ctx, tenantID, rem.LeadID())
	if err != nil {
		if errors.Is(err, crmlead.ErrNotFound) {
			return reminder.ErrNotFound
		}
		return fmt.Errorf("crm reminder: read the reminder's lead: %w", err)
	}
	if !leadInScope(lead, onlyAssignedTo) {
		return reminder.ErrNotFound
	}
	return nil
}

// mapReminderError collapses the common reminder errors to the app-layer
// sentinels HTTP handlers branch on.
func mapReminderError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, reminder.ErrNotFound):
		return ErrReminderNotFound
	case errors.Is(err, reminder.ErrConflict):
		return ErrReminderTerminal
	case errors.Is(err, reminder.ErrNotPending):
		return ErrReminderNotPending
	default:
		return fmt.Errorf("crm reminder: %w", err)
	}
}
