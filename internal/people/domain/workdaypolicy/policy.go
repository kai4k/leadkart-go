// Package workdaypolicy is one company's workday rules.
package workdaypolicy

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

const (
	minutesPerDay = 24 * 60
	maxGrace      = 240
)

// ErrVersionConflict says the rules changed since they were read.
var ErrVersionConflict = errors.New("workday policy: version conflict")

// ErrNoWorkingDay says the weekly offs leave no day to work.
var ErrNoWorkingDay = errors.New("workday policy: no working weekday left")

// OutOfRangeError names the field whose value is outside its bounds.
type OutOfRangeError struct{ Field string }

func (e OutOfRangeError) Error() string { return "workday policy: out of range: " + e.Field }

// ReportMode says whether members write a daily report.
type ReportMode string

// The modes: no reports, reports as wished, reports expected (a reminder is sent).
const (
	ReportsOff      ReportMode = "off"
	ReportsOptional ReportMode = "optional"
	ReportsRequired ReportMode = "required"
)

// Settings are the rules. Minutes are minutes of the business day (0 = midnight).
type Settings struct {
	WorkStartMinute   int
	LateGraceMinutes  int
	HalfDayMinMinutes int
	FullDayMinMinutes int
	WeeklyOffWeekdays []time.Weekday
	// SaturdayOffWeeks are the Saturdays of a month (1-5) that are off.
	SaturdayOffWeeks []int
	// LeaveYearStartMonth is the month the leave year begins on its 1st.
	LeaveYearStartMonth time.Month
	ReportMode          ReportMode
	// ReportDueMinute is when the daily report is due.
	ReportDueMinute int
}

// ReportDueAt is the instant the report for the day starting at dayStart falls due.
func (s Settings) ReportDueAt(dayStart time.Time) time.Time {
	return dayStart.Add(time.Duration(s.ReportDueMinute) * time.Minute)
}

// LeaveYear is the leave year holding the date d, named by the calendar year it starts in.
func (s Settings) LeaveYear(d time.Time) int {
	if d.Month() < s.LeaveYearStartMonth {
		return d.Year() - 1
	}
	return d.Year()
}

// LeaveYearStart is the first date of the leave year.
func (s Settings) LeaveYearStart(year int) time.Time {
	return time.Date(year, s.LeaveYearStartMonth, 1, 0, 0, 0, 0, time.UTC)
}

// Defaults are what a company with no stored policy works by.
func Defaults() Settings {
	return Settings{
		WorkStartMinute: 570, LateGraceMinutes: 15, HalfDayMinMinutes: 240, FullDayMinMinutes: 480,
		WeeklyOffWeekdays: []time.Weekday{time.Sunday}, SaturdayOffWeeks: []int{},
		LeaveYearStartMonth: time.April, ReportMode: ReportsOptional, ReportDueMinute: 1200,
	}
}

// Changes is a partial update; a nil field is left as it is.
type Changes struct {
	WorkStartMinute     *int
	LateGraceMinutes    *int
	HalfDayMinMinutes   *int
	FullDayMinMinutes   *int
	WeeklyOffWeekdays   *[]time.Weekday
	SaturdayOffWeeks    *[]int
	LeaveYearStartMonth *int
	ReportMode          *ReportMode
	ReportDueMinute     *int
}

// Changed is the event of a policy that moved to Version.
type Changed struct {
	TenantID    tenancy.ID
	Version     int64
	ChangedKeys []string
	At          time.Time
}

// Policy is the aggregate, one per company.
type Policy struct {
	tenantID  tenancy.ID
	version   int64
	settings  Settings
	updatedAt time.Time
	events    []Changed
}

// New is the unstored default policy, version 0.
func New(tenantID tenancy.ID) (*Policy, error) {
	if tenantID == "" {
		return nil, errors.New("workday policy: tenant id required")
	}
	return &Policy{tenantID: tenantID, settings: Defaults()}, nil
}

// UnmarshalFromDB rehydrates a stored policy without validating it.
func UnmarshalFromDB(tenantID tenancy.ID, version int64, s Settings, updatedAt time.Time) *Policy {
	return &Policy{tenantID: tenantID, version: version, settings: s, updatedAt: updatedAt}
}

// TenantID is the company the rules belong to.
func (p *Policy) TenantID() tenancy.ID { return p.tenantID }

// Version counts the saved changes; 0 is the unstored default.
func (p *Policy) Version() int64 { return p.version }

// UpdatedAt is when the rules last changed.
func (p *Policy) UpdatedAt() time.Time { return p.updatedAt }

// Settings returns a copy.
func (p *Policy) Settings() Settings {
	s := p.settings
	s.WeeklyOffWeekdays = slices.Clone(s.WeeklyOffWeekdays)
	s.SaturdayOffWeeks = slices.Clone(s.SaturdayOffWeeks)
	return s
}

// PullEvents drains the recorded events.
func (p *Policy) PullEvents() []Changed {
	out := p.events
	p.events = nil
	return out
}

// Change applies c to the policy read at expectedVersion. It reports whether anything moved.
func (p *Policy) Change(expectedVersion int64, c Changes, now time.Time) (bool, error) {
	if expectedVersion != p.version {
		return false, ErrVersionConflict
	}
	next := p.Settings()
	var keys []string
	setInt := func(key string, to *int, dst *int) {
		if to != nil && *to != *dst {
			*dst = *to
			keys = append(keys, key)
		}
	}
	setInt("work_start_minute", c.WorkStartMinute, &next.WorkStartMinute)
	setInt("late_grace_minutes", c.LateGraceMinutes, &next.LateGraceMinutes)
	setInt("half_day_min_minutes", c.HalfDayMinMinutes, &next.HalfDayMinMinutes)
	setInt("full_day_min_minutes", c.FullDayMinMinutes, &next.FullDayMinMinutes)
	if c.WeeklyOffWeekdays != nil {
		days := slices.Clone(*c.WeeklyOffWeekdays)
		slices.Sort(days)
		if days = slices.Compact(days); !slices.Equal(days, next.WeeklyOffWeekdays) {
			next.WeeklyOffWeekdays = days
			keys = append(keys, "weekly_off_weekdays")
		}
	}
	if c.SaturdayOffWeeks != nil {
		weeks := slices.Clone(*c.SaturdayOffWeeks)
		slices.Sort(weeks)
		if weeks = slices.Compact(weeks); !slices.Equal(weeks, next.SaturdayOffWeeks) {
			next.SaturdayOffWeeks = weeks
			keys = append(keys, "saturday_off_weeks")
		}
	}
	if c.LeaveYearStartMonth != nil {
		start := int(next.LeaveYearStartMonth)
		setInt("leave_year_start_month", c.LeaveYearStartMonth, &start)
		next.LeaveYearStartMonth = time.Month(start)
	}
	if c.ReportMode != nil && *c.ReportMode != next.ReportMode {
		next.ReportMode = *c.ReportMode
		keys = append(keys, "report_mode")
	}
	setInt("report_due_minute", c.ReportDueMinute, &next.ReportDueMinute)
	if err := validate(next); err != nil {
		return false, err
	}
	if len(keys) == 0 {
		return false, nil
	}
	p.settings, p.version, p.updatedAt = next, p.version+1, now.UTC()
	p.events = append(p.events, Changed{TenantID: p.tenantID, Version: p.version, ChangedKeys: keys, At: p.updatedAt})
	return true, nil
}

func validate(s Settings) error {
	outside := func(v, lo, hi int) bool { return v < lo || v > hi }
	switch {
	case outside(s.WorkStartMinute, 0, minutesPerDay-1):
		return OutOfRangeError{"work_start_minute"}
	case outside(s.LateGraceMinutes, 0, maxGrace):
		return OutOfRangeError{"late_grace_minutes"}
	case outside(s.FullDayMinMinutes, 0, minutesPerDay):
		return OutOfRangeError{"full_day_min_minutes"}
	case outside(s.HalfDayMinMinutes, 0, s.FullDayMinMinutes):
		return OutOfRangeError{"half_day_min_minutes"}
	case outside(s.ReportDueMinute, 0, minutesPerDay-1):
		return OutOfRangeError{"report_due_minute"}
	case s.ReportMode != ReportsOff && s.ReportMode != ReportsOptional && s.ReportMode != ReportsRequired:
		return OutOfRangeError{"report_mode"}
	}
	if outside(int(s.LeaveYearStartMonth), int(time.January), int(time.December)) {
		return OutOfRangeError{"leave_year_start_month"}
	}
	for _, d := range s.WeeklyOffWeekdays {
		if outside(int(d), int(time.Sunday), int(time.Saturday)) {
			return OutOfRangeError{"weekly_off_weekdays"}
		}
	}
	for _, w := range s.SaturdayOffWeeks {
		if outside(w, 1, 5) {
			return OutOfRangeError{"saturday_off_weeks"}
		}
	}
	// s.WeeklyOffWeekdays is sorted and distinct
	if len(s.WeeklyOffWeekdays) >= 7 {
		return ErrNoWorkingDay
	}
	return nil
}

// Repository stores one policy per company.
type Repository interface {
	// UpdateByID hands fn the stored policy, or the defaults at version 0.
	UpdateByID(ctx context.Context, tenantID tenancy.ID, fn func(*Policy) (bool, error)) error
}
