package query

import (
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/homefacts"
)

func TestWindow(t *testing.T) {
	t.Parallel()
	today := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	for key, want := range map[PeriodKey][3]string{
		PeriodToday:       {"2026-12-17", "2026-12-17", "2026-11-01"},
		PeriodThisMonth:   {"2026-12-01", "2026-12-31", "2026-11-01"},
		PeriodLastMonth:   {"2026-11-01", "2026-11-30", "2026-10-01"},
		PeriodThisQuarter: {"2026-10-01", "2026-12-31", "2026-07-01"},
		PeriodThisFY:      {"2026-04-01", "2027-03-31", "2025-04-01"},
	} {
		w := newWindow(key, today, homefacts.BusinessPolicy{OffsetMinutes: 330})
		got := [3]string{w.fromDay.Format(time.DateOnly), w.toDay.Format(time.DateOnly), w.prevDay.Format(time.DateOnly)}
		if got != want {
			t.Errorf("%s = %v, want %v", key, got, want)
		}
	}
	if _, err := ParsePeriod("yesterday"); err == nil {
		t.Error("an unknown period is refused")
	}
}
