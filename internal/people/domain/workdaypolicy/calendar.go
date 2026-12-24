package workdaypolicy

import (
	"slices"
	"time"
)

// DayKind is what the calendar says about a date.
type DayKind string

// The kinds of a date.
const (
	Working   DayKind = "working"
	WeeklyOff DayKind = "weekly_off"
	Holiday   DayKind = "holiday"
)

// Calendar is the policy's weekly offs plus the active public holidays, keyed YYYY-MM-DD.
type Calendar struct {
	Policy   Settings
	Holidays map[string]string
}

// Kind classifies the calendar date d; a holiday wins over a weekly off.
func (c Calendar) Kind(d time.Time) DayKind {
	if _, ok := c.Holidays[d.Format(time.DateOnly)]; ok {
		return Holiday
	}
	if slices.Contains(c.Policy.WeeklyOffWeekdays, d.Weekday()) ||
		d.Weekday() == time.Saturday && slices.Contains(c.Policy.SaturdayOffWeeks, (d.Day()-1)/7+1) {
		return WeeklyOff
	}
	return Working
}
