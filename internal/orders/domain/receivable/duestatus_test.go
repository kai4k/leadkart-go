package receivable_test

import (
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
)

func day(s string) time.Time {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestStatusOf(t *testing.T) {
	today := day("2026-12-10")
	tests := []struct {
		name        string
		due         string
		outstanding int64
		soon        int
		want        receivable.Status
	}{
		{"paid wins over a past due date", "2026-11-01", 0, 3, receivable.StatusPaid},
		{"paid in advance (negative)", "2026-11-01", -500, 3, receivable.StatusPaid},
		{"far in the future", "2027-01-01", 100, 3, receivable.StatusNotDue},
		{"just beyond the soon window", "2026-12-14", 100, 3, receivable.StatusNotDue},
		{"last day of the soon window", "2026-12-13", 100, 3, receivable.StatusDueSoon},
		{"tomorrow", "2026-12-11", 100, 3, receivable.StatusDueSoon},
		{"today", "2026-12-10", 100, 3, receivable.StatusDueToday},
		{"yesterday", "2026-12-09", 100, 3, receivable.StatusOverdue},
		{"soon window of zero never says soon", "2026-12-11", 100, 0, receivable.StatusNotDue},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := receivable.StatusOf(day(tc.due), tc.outstanding, today, tc.soon); got != tc.want {
				t.Fatalf("StatusOf = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestDaysPastDue(t *testing.T) {
	t.Parallel()
	today := day("2026-12-10")
	if got := receivable.DaysPastDue(day("2026-12-10"), today); got != 0 {
		t.Fatalf("due today = %d, want 0", got)
	}
	if got := receivable.DaysPastDue(day("2026-12-11"), today); got != 0 {
		t.Fatalf("not yet due = %d, want 0", got)
	}
	if got := receivable.DaysPastDue(day("2026-11-10"), today); got != 30 {
		t.Fatalf("30 days late = %d, want 30", got)
	}
}

func TestBucketOf(t *testing.T) {
	t.Parallel()
	for days, want := range map[int]receivable.Bucket{
		0: receivable.BucketNotDue, 1: receivable.Bucket1to30, 30: receivable.Bucket1to30,
		31: receivable.Bucket31to60, 60: receivable.Bucket31to60, 61: receivable.Bucket61to90,
		90: receivable.Bucket61to90, 91: receivable.Bucket90Plus, 400: receivable.Bucket90Plus,
	} {
		if got := receivable.BucketOf(days); got != want {
			t.Errorf("BucketOf(%d) = %s, want %s", days, got, want)
		}
	}
}

func TestDueRangeForBucket(t *testing.T) {
	t.Parallel()
	today := day("2026-12-10")
	from, to := receivable.DueRange(receivable.Bucket1to30, today)
	if from == nil || to == nil || from.Format(time.DateOnly) != "2026-11-10" || to.Format(time.DateOnly) != "2026-12-09" {
		t.Fatalf("1-30 = %v..%v", from, to)
	}
	from, to = receivable.DueRange(receivable.Bucket90Plus, today)
	if from != nil || to == nil || to.Format(time.DateOnly) != "2026-09-10" {
		t.Fatalf("90+ = %v..%v", from, to)
	}
	from, to = receivable.DueRange(receivable.BucketNotDue, today)
	if from == nil || from.Format(time.DateOnly) != "2026-12-10" || to != nil {
		t.Fatalf("not_due = %v..%v", from, to)
	}
}

func TestDueRangeForStatus(t *testing.T) {
	t.Parallel()
	today := day("2026-12-10")
	from, to := receivable.DueRangeOfStatus(receivable.StatusOverdue, today, 3)
	if from != nil || to == nil || to.Format(time.DateOnly) != "2026-12-09" {
		t.Fatalf("overdue = %v..%v", from, to)
	}
	from, to = receivable.DueRangeOfStatus(receivable.StatusDueSoon, today, 3)
	if from.Format(time.DateOnly) != "2026-12-11" || to.Format(time.DateOnly) != "2026-12-13" {
		t.Fatalf("due_soon = %v..%v", from, to)
	}
	from, to = receivable.DueRangeOfStatus(receivable.StatusNotDue, today, 3)
	if from.Format(time.DateOnly) != "2026-12-14" || to != nil {
		t.Fatalf("not_due = %v..%v", from, to)
	}
}
