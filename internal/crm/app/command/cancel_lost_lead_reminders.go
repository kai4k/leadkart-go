package command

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

// LostLeadReminderReason is the reason a lost lead's follow-ups are cancelled with.
const LostLeadReminderReason = "The lead was lost: its follow-ups ended."

// CancelLostLeadRemindersCommand ends the pending reminders of a lead that was lost. By is the member who lost it: the
// cancellation is theirs in the audit trail.
type CancelLostLeadRemindersCommand struct {
	TenantID tenant.ID
	LeadID   crmlead.ID
	By       string
}

// CancelLostLeadRemindersHandler cancels, one reminder per transaction, every pending reminder of a lost lead. A
// reminder is kept (cancelled, with its reason, never deleted) and its cancellation is an event like any other
// (audited, and the lead's next follow-up recomputes). Losing a lead ends its follow-ups for good: reopening it does
// not bring them back. A converted lead keeps its reminders (a customer is called again). Safe to run twice: a
// reminder already done is skipped.
type CancelLostLeadRemindersHandler struct {
	reminders reminder.Repository
	now       func() time.Time
}

// NewCancelLostLeadRemindersHandler wires the handler.
func NewCancelLostLeadRemindersHandler(reminders reminder.Repository, now func() time.Time) CancelLostLeadRemindersHandler {
	if reminders == nil || now == nil {
		panic("command: NewCancelLostLeadRemindersHandler reminders repository and clock required")
	}
	return CancelLostLeadRemindersHandler{reminders: reminders, now: now}
}

// Handle cancels every pending reminder of the lead, and returns how many it cancelled. An error is returned for the
// caller to retry: the reminders cancelled so far stay cancelled.
func (h CancelLostLeadRemindersHandler) Handle(ctx context.Context, cmd CancelLostLeadRemindersCommand) (int, error) {
	if cmd.TenantID.IsZero() || cmd.LeadID.IsZero() || cmd.By == "" {
		return 0, errors.New("crm cancel_lost_lead_reminders: tenant, lead and member required")
	}
	cancelled := 0
	// the first page again and again: each cancelled reminder leaves the pending set, so the loop ends when none is left
	// (a bound of rounds keeps a reminder that cannot be cancelled from looping)
	for range maxLostLeadRounds {
		page, err := h.reminders.ListPagePending(ctx, cmd.TenantID, reminder.PendingFilter{LeadID: cmd.LeadID}, pagination.Cursor{}, pagination.MaxPageSize)
		if err != nil {
			return cancelled, fmt.Errorf("crm cancel_lost_lead_reminders: list: %w", err)
		}
		if len(page.Items) == 0 {
			return cancelled, nil
		}
		for _, r := range page.Items {
			id := r.ID()
			err := h.reminders.UpdateByID(ctx, cmd.TenantID, id, func(r *reminder.Reminder) (bool, error) {
				if err := r.Cancel(cmd.By, LostLeadReminderReason, h.now()); err != nil {
					return false, err
				}
				return true, nil
			})
			switch {
			case err == nil:
				cancelled++
			case errors.Is(err, reminder.ErrConflict), errors.Is(err, reminder.ErrNotFound):
				// done or gone since the list: nothing to cancel
			default:
				return cancelled, fmt.Errorf("crm cancel_lost_lead_reminders: cancel %s: %w", id, err)
			}
		}
	}
	return cancelled, fmt.Errorf("crm cancel_lost_lead_reminders: lead %s still has pending reminders after %d rounds", cmd.LeadID, maxLostLeadRounds)
}

// maxLostLeadRounds bounds the rounds of 200 reminders a lost lead's cancellation may take.
const maxLostLeadRounds = 50
