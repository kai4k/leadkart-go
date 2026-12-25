package query

import (
	"errors"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
)

// PeriodKey is the date range of the period-shaped widgets.
type PeriodKey string

// The date ranges a Home answers.
const (
	PeriodToday       PeriodKey = "today"
	PeriodThisMonth   PeriodKey = "this_month"
	PeriodLastMonth   PeriodKey = "last_month"
	PeriodThisQuarter PeriodKey = "this_quarter"
	PeriodThisFY      PeriodKey = "this_fy"
)

// ErrInvalidPeriod is a period this Home does not know.
var ErrInvalidPeriod = errors.New("invalid period")

// ParsePeriod reads a ?period= value; none is this month.
func ParsePeriod(s string) (PeriodKey, error) {
	switch k := PeriodKey(s); k {
	case "":
		return PeriodThisMonth, nil
	case PeriodToday, PeriodThisMonth, PeriodLastMonth, PeriodThisQuarter, PeriodThisFY:
		return k, nil
	}
	return "", ErrInvalidPeriod
}

// PeriodRange is the answered period: business days, both inclusive.
type PeriodRange struct {
	Key  PeriodKey `json:"key"`
	From string    `json:"from"`
	To   string    `json:"to"`
}

// window is the period laid over the business calendar. Days are UTC midnights of business
// dates; from and until are the instants that bound them (until exclusive).
type window struct {
	key         PeriodKey
	fromDay     time.Time
	toDay       time.Time
	from, until time.Time
	// targetDay is where the sales measured against targets start: fromDay, except that
	// today is measured against its month (targets are monthly).
	targetDay  time.Time
	targetFrom time.Time
	// months are the YYYY-MM whose targets sum to the period's target.
	months []string
	// prevDay starts the preceding stretch of as many months (the sales pace).
	prevDay  time.Time
	prevFrom time.Time
}

func newWindow(key PeriodKey, today time.Time, p homefacts.BusinessPolicy) window {
	month := time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, time.UTC)
	w := window{key: key, fromDay: month, toDay: month.AddDate(0, 1, -1)}
	switch key {
	case PeriodToday:
		w.fromDay, w.toDay = today, today
	case PeriodLastMonth:
		w.fromDay, w.toDay = month.AddDate(0, -1, 0), month.AddDate(0, 0, -1)
	case PeriodThisQuarter:
		w.fromDay, w.toDay, _ = reportperiod.QuarterOf(today)
	case PeriodThisFY:
		w.fromDay, w.toDay, _ = reportperiod.FinancialYearOf(today)
	}
	w.targetDay = time.Date(w.fromDay.Year(), w.fromDay.Month(), 1, 0, 0, 0, 0, time.UTC)
	for m := w.targetDay; !m.After(w.toDay); m = m.AddDate(0, 1, 0) {
		w.months = append(w.months, m.Format(periodLayout))
	}
	w.prevDay = w.targetDay.AddDate(0, -len(w.months), 0)
	at := func(day time.Time) time.Time { return expiry.DayStart(day, p.OffsetMinutes).UTC() }
	w.from, w.until = at(w.fromDay), at(w.toDay.AddDate(0, 0, 1))
	w.targetFrom, w.prevFrom = at(w.targetDay), at(w.prevDay)
	return w
}

// daysBetween counts whole days from one UTC midnight to another.
func daysBetween(from, to time.Time) int { return int(to.Sub(from).Hours() / 24) }
