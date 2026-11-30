package receivable_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
)

func TestTierOf(t *testing.T) {
	t.Parallel()
	for status, want := range map[receivable.Status]receivable.Tier{
		receivable.StatusDueSoon: receivable.TierDueSoon, receivable.StatusDueToday: receivable.TierDueToday, receivable.StatusOverdue: receivable.TierOverdue,
	} {
		got, ok := receivable.TierOf(status)
		require.True(t, ok)
		require.Equal(t, want, got)
	}
	for _, status := range []receivable.Status{receivable.StatusPaid, receivable.StatusNotDue} {
		_, ok := receivable.TierOf(status)
		require.False(t, ok, "%s is never alerted", status)
	}
}

func TestAlertDue(t *testing.T) {
	t.Parallel()
	day := func(s string) *time.Time {
		d, err := time.Parse("2006-01-02", s)
		require.NoError(t, err)
		return &d
	}
	today := *day("2026-12-20")
	tests := []struct {
		name      string
		current   receivable.Tier
		stored    receivable.Tier
		alertedOn *time.Time
		want      bool
	}{
		{"nothing to alert", "", "", nil, false},
		{"first time due soon", receivable.TierDueSoon, "", nil, true},
		{"due soon again the next day", receivable.TierDueSoon, receivable.TierDueSoon, day("2026-12-19"), false},
		{"due soon rises to due today", receivable.TierDueToday, receivable.TierDueSoon, day("2026-12-18"), true},
		{"due today rises to overdue", receivable.TierOverdue, receivable.TierDueToday, day("2026-12-19"), true},
		{"overdue alerted yesterday", receivable.TierOverdue, receivable.TierOverdue, day("2026-12-19"), false},
		{"overdue alerted six days ago", receivable.TierOverdue, receivable.TierOverdue, day("2026-12-14"), false},
		{"overdue alerted seven days ago", receivable.TierOverdue, receivable.TierOverdue, day("2026-12-13"), true},
		{"a due date moved out leaves the stored tier above the current one", receivable.TierDueSoon, receivable.TierOverdue, day("2026-12-01"), false},
		{"overdue with no recorded day never repeats", receivable.TierOverdue, receivable.TierOverdue, nil, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, receivable.AlertDue(tc.current, tc.stored, tc.alertedOn, today))
		})
	}
}
