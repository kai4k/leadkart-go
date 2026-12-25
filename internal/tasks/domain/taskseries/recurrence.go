package taskseries

import (
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/errs"
)

// Kind is how often a series repeats.
type Kind string

// The recurrence kinds.
const (
	Daily   Kind = "daily"
	Weekly  Kind = "weekly"
	Monthly Kind = "monthly"
)

var (
	// ErrInvalidRecurrence is a kind outside daily, weekly and monthly.
	ErrInvalidRecurrence = errs.New(errs.KindInvalidInput, "task_series", "recurrence must be daily, weekly or monthly")
	// ErrNoWeekdays is a weekly series with no (or a bad) weekday.
	ErrNoWeekdays = errs.New(errs.KindInvalidInput, "task_series", "a weekly series needs at least one weekday")
	// ErrInvalidMonthDay is a monthly series with a day outside 1 to 31.
	ErrInvalidMonthDay = errs.New(errs.KindInvalidInput, "task_series", "month_day must be between 1 and 31")
)

// Recurrence is the rule that dates a series. Dates are civil days held as UTC midnight.
type Recurrence struct {
	Kind     Kind
	Weekdays []time.Weekday // weekly only
	MonthDay int            // monthly only; past the month's end means its last day
}

// normalize checks the rule and drops the fields its kind does not read.
func (r Recurrence) normalize() (Recurrence, error) {
	switch r.Kind {
	case Daily:
		return Recurrence{Kind: Daily}, nil
	case Weekly:
		days := slices.Clone(r.Weekdays)
		slices.Sort(days)
		days = slices.Compact(days)
		if len(days) == 0 || days[0] < time.Sunday || days[len(days)-1] > time.Saturday {
			return r, ErrNoWeekdays
		}
		return Recurrence{Kind: Weekly, Weekdays: days}, nil
	case Monthly:
		if r.MonthDay < 1 || r.MonthDay > 31 {
			return r, ErrInvalidMonthDay
		}
		return Recurrence{Kind: Monthly, MonthDay: r.MonthDay}, nil
	default:
		return r, fmt.Errorf("%w: %q", ErrInvalidRecurrence, r.Kind)
	}
}

// Next is the first occurrence strictly after the given day.
func (r Recurrence) Next(after time.Time) time.Time {
	day := after.AddDate(0, 0, 1)
	// 62 days covers every rule: two months hold every month day.
	for range 62 {
		if r.falls(day) {
			break
		}
		day = day.AddDate(0, 0, 1)
	}
	return day
}

// onOrAfter is the first occurrence on or after day.
func (r Recurrence) onOrAfter(day time.Time) time.Time { return r.Next(day.AddDate(0, 0, -1)) }

func (r Recurrence) falls(day time.Time) bool {
	switch r.Kind {
	case Weekly:
		return slices.Contains(r.Weekdays, day.Weekday())
	case Monthly:
		last := time.Date(day.Year(), day.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day()
		return day.Day() == min(r.MonthDay, last)
	default:
		return true
	}
}

func (r Recurrence) equal(o Recurrence) bool {
	return r.Kind == o.Kind && r.MonthDay == o.MonthDay && slices.Equal(r.Weekdays, o.Weekdays)
}
