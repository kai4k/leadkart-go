// Package receivable holds the pure rules of what customers owe: the due status of an invoice,
// its ageing bucket and the due-date ranges that answer a status or bucket filter. They are
// derived on the company's business date and live here once, so the list, the ageing and the
// Home cannot disagree (design invoice-due-dates-design.md). Dates are midnight-UTC time.Time
// values of the business day (expiry.BusinessDay).
package receivable

import "time"

// Status is where an open invoice stands against its due date. Only [StatusOverdue] is red.
type Status string

// The closed set.
const (
	StatusPaid     Status = "paid"
	StatusNotDue   Status = "not_due"
	StatusDueSoon  Status = "due_soon"
	StatusDueToday Status = "due_today"
	StatusOverdue  Status = "overdue"
	// StatusOnAccount is an opening on-account receipt (lane OA, review M-2): a credit on the customer's
	// account, never due and never paid. Only GET /orders/opening-receivables/{id} answers it; no list is
	// filtered by it and no scan alerts on it.
	StatusOnAccount Status = "on_account"
	// StatusCancelled is a cancelled opening entry: it owes nothing and is not paid. Only the same GET answers it.
	StatusCancelled Status = "cancelled"
)

// IsValid reports whether s is a status a list may be filtered by (paid rows are never listed).
func (s Status) IsValid() bool {
	switch s {
	case StatusNotDue, StatusDueSoon, StatusDueToday, StatusOverdue:
		return true
	}
	return false
}

// Bucket is the ageing bucket: days PAST DUE, the canon of QuickBooks, Xero and Tally.
type Bucket string

// The closed set.
const (
	BucketNotDue   Bucket = "not_due"
	Bucket1to30    Bucket = "1-30"
	Bucket31to60   Bucket = "31-60"
	Bucket61to90   Bucket = "61-90"
	Bucket90Plus   Bucket = "90+"
	maxBucketRange        = 90
)

// IsValid reports whether b is a known bucket.
func (b Bucket) IsValid() bool {
	switch b {
	case BucketNotDue, Bucket1to30, Bucket31to60, Bucket61to90, Bucket90Plus:
		return true
	}
	return false
}

const day = 24 * time.Hour

// StatusOf derives the status. outstanding <= 0 is paid (including paid in advance). dueSoonDays
// is the policy window; 0 turns "due soon" off.
func StatusOf(dueOn time.Time, outstandingPaise int64, today time.Time, dueSoonDays int) Status {
	switch {
	case outstandingPaise <= 0:
		return StatusPaid
	case dueOn.Before(today):
		return StatusOverdue
	case dueOn.Equal(today):
		return StatusDueToday
	case dueSoonDays > 0 && !dueOn.After(today.Add(time.Duration(dueSoonDays)*day)):
		return StatusDueSoon
	}
	return StatusNotDue
}

// DaysPastDue is how many whole days dueOn is behind today; 0 when it is not yet past.
func DaysPastDue(dueOn, today time.Time) int {
	if !dueOn.Before(today) {
		return 0
	}
	return int(today.Sub(dueOn) / day)
}

// BucketOf maps days past due to its ageing bucket.
func BucketOf(daysPastDue int) Bucket {
	switch {
	case daysPastDue <= 0:
		return BucketNotDue
	case daysPastDue <= 30:
		return Bucket1to30
	case daysPastDue <= 60:
		return Bucket31to60
	case daysPastDue <= maxBucketRange:
		return Bucket61to90
	}
	return Bucket90Plus
}

func ptr(t time.Time) *time.Time { return &t }

// DueRange is the inclusive due-date range (nil = unbounded) of a bucket on the day today.
func DueRange(b Bucket, today time.Time) (from, to *time.Time) {
	back := func(n int) time.Time { return today.Add(-time.Duration(n) * day) }
	switch b {
	case BucketNotDue:
		return ptr(today), nil
	case Bucket1to30:
		return ptr(back(30)), ptr(back(1))
	case Bucket31to60:
		return ptr(back(60)), ptr(back(31))
	case Bucket61to90:
		return ptr(back(90)), ptr(back(61))
	case Bucket90Plus:
		return nil, ptr(back(91))
	}
	return nil, nil
}

// DueRangeOfStatus is the inclusive due-date range of a status on the day today.
func DueRangeOfStatus(s Status, today time.Time, dueSoonDays int) (from, to *time.Time) {
	soonEnd := today.Add(time.Duration(dueSoonDays) * day)
	switch s {
	case StatusOverdue:
		return nil, ptr(today.Add(-day))
	case StatusDueToday:
		return ptr(today), ptr(today)
	case StatusDueSoon:
		return ptr(today.Add(day)), ptr(soonEnd)
	case StatusNotDue:
		return ptr(soonEnd.Add(day)), nil
	}
	return nil, nil
}
