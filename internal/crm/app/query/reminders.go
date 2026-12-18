package query

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
)

// ReminderView is the wire-shaped read model for the pending-reminders
// dashboard — strict CQRS (ADR 0060): the query projects the aggregate to a
// View so the domain type never leaks to the port.
type ReminderView struct {
	ID                       string
	TenantID                 string
	LeadID                   string
	AssignedToMembershipID   string
	ResponsibleMembershipID  string
	CreatedByMembershipID    string
	SourceCallLogID          string
	Type                     string
	State                    string
	DueAt                    time.Time
	Notes                    string
	SentAt                   time.Time
	MarkedSentByMembershipID string
	CancelledAt              time.Time
	CancelledByMembershipID  string
	CancelReason             string
	CreatedAt                time.Time

	// the lead the reminder belongs to, named by the follow-ups worklist and by a reschedule (zero elsewhere)
	LeadName, LeadPhoneE164, LeadCity string
}

func reminderToView(r *reminder.Reminder) ReminderView {
	return ReminderView{
		ID:                       r.ID().String(),
		TenantID:                 r.TenantID().String(),
		LeadID:                   r.LeadID().String(),
		AssignedToMembershipID:   r.AssignedToMembershipID(),
		ResponsibleMembershipID:  r.ResponsibleMembershipID(),
		CreatedByMembershipID:    r.CreatedByMembershipID(),
		SourceCallLogID:          r.SourceCallLogID(),
		Type:                     r.Type().String(),
		State:                    r.State().String(),
		DueAt:                    r.DueAt(),
		Notes:                    r.Notes(),
		SentAt:                   r.SentAt(),
		MarkedSentByMembershipID: r.MarkedSentByMembershipID(),
		CancelledAt:              r.CancelledAt(),
		CancelledByMembershipID:  r.CancelledByMembershipID(),
		CancelReason:             r.CancelReason(),
		CreatedAt:                r.CreatedAt(),
	}
}
