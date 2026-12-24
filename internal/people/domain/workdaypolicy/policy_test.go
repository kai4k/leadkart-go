package workdaypolicy_test

import (
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/people/domain/workdaypolicy"
)

func TestPolicy_Change(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 4, 0, 0, 0, time.UTC)
	num := func(v int) *int { return &v }
	all := []time.Weekday{0, 1, 2, 3, 4, 5, 6}
	for _, tc := range []struct {
		name    string
		version int64
		changes workdaypolicy.Changes
		moved   bool
		err     error
		field   string
	}{
		{name: "moves", changes: workdaypolicy.Changes{WorkStartMinute: num(600)}, moved: true},
		{name: "same value", changes: workdaypolicy.Changes{WorkStartMinute: num(570)}},
		{name: "stale", version: 3, changes: workdaypolicy.Changes{WorkStartMinute: num(600)}, err: workdaypolicy.ErrVersionConflict},
		{name: "grace", changes: workdaypolicy.Changes{LateGraceMinutes: num(241)}, field: "late_grace_minutes"},
		{name: "half above full", changes: workdaypolicy.Changes{HalfDayMinMinutes: num(481)}, field: "half_day_min_minutes"},
		{name: "saturday", changes: workdaypolicy.Changes{SaturdayOffWeeks: &[]int{6}}, field: "saturday_off_weeks"},
		{name: "no working day", changes: workdaypolicy.Changes{WeeklyOffWeekdays: &all}, err: workdaypolicy.ErrNoWorkingDay},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p, err := workdaypolicy.New("0190a000-0000-7000-8000-000000000001")
			if err != nil {
				t.Fatal(err)
			}
			moved, err := p.Change(tc.version, tc.changes, now)
			var rng workdaypolicy.OutOfRangeError
			switch {
			case tc.field != "":
				if !errors.As(err, &rng) || rng.Field != tc.field {
					t.Fatalf("err = %v, want out of range %s", err, tc.field)
				}
			case !errors.Is(err, tc.err):
				t.Fatalf("err = %v, want %v", err, tc.err)
			}
			if moved != tc.moved || len(p.PullEvents()) != int(p.Version()) || (p.Version() == 1) != tc.moved {
				t.Fatalf("moved = %v version = %d", moved, p.Version())
			}
		})
	}
}
