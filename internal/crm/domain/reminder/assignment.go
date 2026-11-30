package reminder

import (
	"context"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Assignment is one row of a lead's reminder-move history (ADR 0076 W7): a pending reminder
// followed its lead from one assignee to the next. The repository writes it in the same
// transaction as the move, from the [ReassignedEvent]; rows are append-only and a member who has
// left stays on them.
type Assignment struct {
	ID               string
	ReminderID       ID
	LeadID           crmlead.ID
	PreviousAssignee string
	Assignee         string
	AssignedBy       string // "" when platform staff made the move
	BySupport        bool   // platform staff made the move: the row names no member, never the operator
	Reason           string
	BatchID          string
	At               time.Time
}

// ClosedLister reads a lead's closed reminders (sent or cancelled), newest closed first, keyset-paged on
// (closed instant, id) per ADR 0038: the history the lead page shows beside the pending ones. A reader
// of its own, not part of [Repository]: only this read needs it.
type ClosedLister interface {
	ListClosedByLead(ctx context.Context, tenantID tenant.ID, leadID crmlead.ID, cursor pagination.Cursor, pageSize int) (pagination.Page[*Reminder], error)
}

// AssignmentLister reads the reminder moves of one lead, newest first, keyset-paged per ADR 0038.
type AssignmentLister interface {
	ListByLead(ctx context.Context, tenantID tenant.ID, leadID crmlead.ID, cursor pagination.Cursor, pageSize int) (pagination.Page[Assignment], error)
}
