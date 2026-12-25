package workitem

import (
	"fmt"
	"time"
)

// ValidateReminder refuses a reminder lead time outside 0, 15, 60 and 1440 minutes, and any reminder on a
// task of a lead or of a type other than manual or custom.
func ValidateReminder(minutes int, t Type, leadID string) error {
	switch minutes {
	case 0:
		return nil
	case 15, 60, 1440:
	default:
		return ErrInvalidRemind
	}
	if leadID != "" || (t != TypeManual && t != TypeCustom) {
		return ErrRemindNotAllowed
	}
	return nil
}

// RemindBeforeMinutes is how long before the due time the assignee is reminded; 0 is no reminder.
func (w *WorkItem) RemindBeforeMinutes() int { return w.remindBeforeMinutes }

// RemindedAt is when the reminder went out, zero if it has not.
func (w *WorkItem) RemindedAt() time.Time { return w.remindedAt }

// MarkReminded records the one reminder of a pending or in-progress task; anything else is a no-op.
func (w *WorkItem) MarkReminded(now time.Time) error {
	if now.IsZero() {
		return fmt.Errorf("%w: now required", ErrInvalid)
	}
	if w.remindBeforeMinutes == 0 || !w.remindedAt.IsZero() || (w.state != StatePending && w.state != StateInProgress) {
		return nil
	}
	w.remindedAt = now.UTC()
	w.recordEvent(DueSoonEvent{
		WorkItemID: w.id, TenantID: w.tenantID, AssignedToMembershipID: w.assignedToMembershipID,
		DueAt: w.dueAt, At: now.UTC(),
	})
	return nil
}
