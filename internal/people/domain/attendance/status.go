package attendance

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/people/domain/workdaypolicy"
)

// Status is what the register says of one member's day.
type Status string

// The statuses.
const (
	StatusPresent      Status = "present"
	StatusLate         Status = "late"
	StatusHalfDay      Status = "half_day"
	StatusAbsent       Status = "absent"
	StatusOnLeave      Status = "on_leave"
	StatusHalfDayLeave Status = "half_day_leave"
	StatusHoliday      Status = "holiday"
	StatusWeeklyOff    Status = "weekly_off"
	StatusWorking      Status = "working"
	StatusNotStarted   Status = "not_started"
	StatusNotEnded     Status = "not_ended"
	StatusNotJoined    Status = "not_joined"
	StatusLeft         Status = "left"
)

// Statuses lists every [Status], in the order the register sorts them.
func Statuses() []Status {
	return []Status{
		StatusPresent, StatusLate, StatusHalfDay, StatusAbsent, StatusOnLeave, StatusHalfDayLeave,
		StatusHoliday, StatusWeeklyOff, StatusWorking, StatusNotStarted, StatusNotEnded, StatusNotJoined, StatusLeft,
	}
}

// Leave is how much of a day approved leave covers.
type Leave int

// The covers.
const (
	NoLeave Leave = iota
	HalfLeave
	FullLeave
)

// StatusInput is one member's day; a zero date is not set.
type StatusInput struct {
	Date, Today        time.Time
	StartedAt, EndedAt time.Time
	LateMinutes        int
	WorkedMinutes      int
	Kind               workdaypolicy.DayKind
	Leave              Leave
	JoinedOn, LeftOn   time.Time
	Rules              workdaypolicy.Settings
}

// StatusOf is the register's one rule; "" is a day still in the future with nothing to say.
func StatusOf(in StatusInput) Status {
	switch {
	case in.Date.Before(in.JoinedOn):
		return StatusNotJoined
	case !in.LeftOn.IsZero() && in.Date.After(in.LeftOn):
		return StatusLeft
	case in.Leave == FullLeave:
		return StatusOnLeave
	}
	if in.StartedAt.IsZero() {
		switch {
		case in.Kind == workdaypolicy.Holiday:
			return StatusHoliday
		case in.Kind == workdaypolicy.WeeklyOff:
			return StatusWeeklyOff
		case in.Date.After(in.Today):
			return ""
		case in.Leave == HalfLeave:
			return StatusHalfDayLeave
		case in.Date.Equal(in.Today):
			return StatusNotStarted
		}
		return StatusAbsent
	}
	if in.EndedAt.IsZero() {
		if in.Date.Equal(in.Today) {
			return StatusWorking
		}
		return StatusNotEnded
	}
	switch {
	case in.Leave == HalfLeave && in.WorkedMinutes >= in.Rules.HalfDayMinMinutes:
		return StatusHalfDayLeave
	case in.WorkedMinutes < in.Rules.HalfDayMinMinutes:
		return StatusHalfDay
	case in.WorkedMinutes >= in.Rules.FullDayMinMinutes && in.LateMinutes > 0:
		return StatusLate
	}
	return StatusPresent
}
