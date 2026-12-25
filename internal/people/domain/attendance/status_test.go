package attendance_test

import (
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/people/domain/attendance"
	"github.com/leadkart/leadkart-go/internal/people/domain/workdaypolicy"
)

func TestStatusOf(t *testing.T) {
	t.Parallel()
	today := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	past, ahead := today.AddDate(0, 0, -1), today.AddDate(0, 0, 1)
	at := today.Add(10 * time.Hour)
	rules := workdaypolicy.Settings{HalfDayMinMinutes: 240, FullDayMinMinutes: 480}
	for _, c := range []struct {
		name string
		in   attendance.StatusInput
		want attendance.Status
	}{
		{"before joining", attendance.StatusInput{Date: past, JoinedOn: today}, attendance.StatusNotJoined},
		{"after leaving", attendance.StatusInput{Date: today, LeftOn: past}, attendance.StatusLeft},
		{"full leave", attendance.StatusInput{Date: past, Leave: attendance.FullLeave}, attendance.StatusOnLeave},
		{"holiday", attendance.StatusInput{Date: past, Kind: workdaypolicy.Holiday}, attendance.StatusHoliday},
		{"weekly off", attendance.StatusInput{Date: past, Kind: workdaypolicy.WeeklyOff}, attendance.StatusWeeklyOff},
		{"future", attendance.StatusInput{Date: ahead}, ""},
		{"half leave unworked", attendance.StatusInput{Date: past, Leave: attendance.HalfLeave}, attendance.StatusHalfDayLeave},
		{"not started", attendance.StatusInput{Date: today}, attendance.StatusNotStarted},
		{"absent", attendance.StatusInput{Date: past}, attendance.StatusAbsent},
		{"working", attendance.StatusInput{Date: today, StartedAt: at}, attendance.StatusWorking},
		{"not ended", attendance.StatusInput{Date: past, StartedAt: at}, attendance.StatusNotEnded},
		{"short day", attendance.StatusInput{Date: past, StartedAt: at, EndedAt: at, WorkedMinutes: 100}, attendance.StatusHalfDay},
		{"half leave worked", attendance.StatusInput{Date: past, StartedAt: at, EndedAt: at, WorkedMinutes: 240, Leave: attendance.HalfLeave}, attendance.StatusHalfDayLeave},
		{"late", attendance.StatusInput{Date: past, StartedAt: at, EndedAt: at, WorkedMinutes: 480, LateMinutes: 5}, attendance.StatusLate},
		{"present", attendance.StatusInput{Date: past, StartedAt: at, EndedAt: at, WorkedMinutes: 480}, attendance.StatusPresent},
	} {
		c.in.Today, c.in.Rules = today, rules
		if got := attendance.StatusOf(c.in); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
