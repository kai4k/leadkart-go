package receivable

import "time"

// Tier is how far a receivable has gone on the way to being late, for the scan job's alerts. A
// receivable is alerted once per tier it reaches, and every OverdueRepeatDays while it stays overdue.
type Tier string

// The closed set, in the order a receivable passes through them.
const (
	TierDueSoon  Tier = "due_soon"
	TierDueToday Tier = "due_today"
	TierOverdue  Tier = "overdue"
)

// OverdueRepeatDays is how often an overdue receivable is alerted again.
const OverdueRepeatDays = 7

func (t Tier) rank() int {
	switch t {
	case TierDueSoon:
		return 1
	case TierDueToday:
		return 2
	case TierOverdue:
		return 3
	}
	return 0
}

// TierOf is the tier a status is in; ok is false for a paid or not-yet-due receivable.
func TierOf(s Status) (Tier, bool) {
	switch s {
	case StatusDueSoon:
		return TierDueSoon, true
	case StatusDueToday:
		return TierDueToday, true
	case StatusOverdue:
		return TierOverdue, true
	}
	return "", false
}

// AlertDue decides whether the scan raises an alert for a receivable now. current is the tier it is
// in today, stored the highest tier it was alerted for (empty = never) and alertedOn the business day
// of that alert. A higher tier alerts at once; the overdue tier alerts again every [OverdueRepeatDays];
// a tier at or below the stored one does not (a due date moved out and back never double-alerts the
// same day, and the scan is safe to re-run).
func AlertDue(current, stored Tier, alertedOn *time.Time, today time.Time) bool {
	if current.rank() == 0 {
		return false
	}
	if current.rank() > stored.rank() {
		return true
	}
	return current == TierOverdue && stored == TierOverdue && alertedOn != nil &&
		!today.Before(alertedOn.AddDate(0, 0, OverdueRepeatDays))
}
