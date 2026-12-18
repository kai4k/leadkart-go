package remindertest

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

var _ reminder.AssignmentLister = (*FakeRepository)(nil)

// ListByLead makes the fake repository the reminder-move history reader too: the SQL adapter writes
// a history row for every [reminder.ReassignedEvent] in the move's transaction, so the fake derives
// the same rows from the events it recorded. Newest first.
func (r *FakeRepository) ListByLead(_ context.Context, tenantID tenant.ID, leadID crmlead.ID, cursor pagination.Cursor, pageSize int) (pagination.Page[reminder.Assignment], error) {
	var rows []reminder.Assignment
	for _, evs := range r.EmittedEventsByReminder {
		for i, e := range evs {
			ev, ok := e.(reminder.ReassignedEvent)
			if !ok || ev.LeadID != leadID {
				continue
			}
			// the id sorts by time, then by emission order, so two moves at one instant keep their order
			rows = append(rows, reminder.Assignment{
				ID: fmt.Sprintf("%020d-%08d-%s", ev.At.UnixNano(), i, ev.ReminderID), ReminderID: ev.ReminderID, LeadID: ev.LeadID,
				PreviousAssignee: ev.PreviousAssignee, Assignee: ev.NewAssignee, AssignedBy: ev.ReassignedByMembershipID,
				Reason: ev.Reason, BatchID: ev.BatchID, At: ev.At,
			})
		}
	}
	slices.SortStableFunc(rows, func(a, b reminder.Assignment) int {
		if c := b.At.Compare(a.At); c != 0 {
			return c
		}
		return strings.Compare(b.ID, a.ID)
	})
	if cursor.ID != "" {
		rows = slices.DeleteFunc(rows, func(a reminder.Assignment) bool {
			c := a.At.Compare(cursor.SortValue)
			return c > 0 || (c == 0 && a.ID >= cursor.ID)
		})
	}
	return pagination.BuildPage(rows, pagination.ClampPageSize(pageSize), pagination.BindTenant(pagination.ListCrmReminderAssignments, tenantID), func(a reminder.Assignment) pagination.Cursor {
		return pagination.Cursor{SortValue: a.At, ID: a.ID}
	})
}
