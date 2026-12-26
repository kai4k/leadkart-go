package reportperiod

import (
	"fmt"
	"regexp"
	"strconv"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
)

// The caps of v0 reports.
const (
	// MaxPeriodDays is the longest period, both ends counted.
	MaxPeriodDays = 366
	// MaxReportRows is the most rows a report answers as JSON.
	MaxReportRows = 5_000
	// MaxGSTSourceRows is the most source lines a GST return reads.
	MaxGSTSourceRows = 100_000
)

// The refusal codes of a period.
const (
	CodeInvalidPeriod       = "invalid_period"
	CodePeriodTooLong       = "period_too_long"
	CodeInvalidReturnPeriod = "invalid_return_period"
)

// Error is a refused period: a stable code and, for a bad side, the fields.
type Error struct {
	Code   string
	Fields map[string][]string
}

// Error implements error.
func (e *Error) Error() string { return "reportperiod: " + e.Code }

// Period is an inclusive range of business days.
type Period struct{ From, To time.Time }

// Parse reads the two sides of a period: both required, YYYY-MM-DD, to not
// before from, and at most [MaxPeriodDays] days.
func Parse(fromRaw, toRaw string) (Period, *Error) {
	from, fromErr := time.Parse(time.DateOnly, fromRaw)
	to, toErr := time.Parse(time.DateOnly, toRaw)
	bad := map[string][]string{}
	if fromErr != nil {
		bad["from"] = []string{CodeInvalidPeriod}
	}
	if toErr != nil {
		bad["to"] = []string{CodeInvalidPeriod}
	}
	if fromErr == nil && toErr == nil && to.Before(from) {
		bad["from"], bad["to"] = []string{CodeInvalidPeriod}, []string{CodeInvalidPeriod}
	}
	if len(bad) > 0 {
		return Period{}, &Error{Code: CodeInvalidPeriod, Fields: bad}
	}
	if to.After(from.AddDate(0, 0, MaxPeriodDays-1)) {
		return Period{}, &Error{Code: CodePeriodTooLong}
	}
	return Period{From: from, To: to}, nil
}

// Instants is the half-open range of instants the period covers in the zone
// offsetMinutes east of UTC.
func (p Period) Instants(offsetMinutes int) (start, end time.Time) {
	return expiry.DayStart(p.From, offsetMinutes), expiry.DayStart(p.To.AddDate(0, 0, 1), offsetMinutes)
}

func date(year int, month time.Month, day int) time.Time {
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
}

// FinancialYearOf is the Indian financial year (1 April to 31 March) holding
// the business day, labelled "YYYY-YY".
func FinancialYearOf(day time.Time) (start, end time.Time, label string) {
	year := day.Year()
	if day.Month() < time.April {
		year--
	}
	return date(year, time.April, 1), date(year+1, time.March, 31), fmt.Sprintf("%04d-%02d", year, (year+1)%100)
}

var financialYearPattern = regexp.MustCompile(`^(\d{4})-(\d{2})$`)

// ParseFinancialYear reads a "YYYY-YY" label into its first and last day.
func ParseFinancialYear(raw string) (start, end time.Time, err *Error) {
	if m := financialYearPattern.FindStringSubmatch(raw); m != nil {
		year, _ := strconv.Atoi(m[1])
		tail, _ := strconv.Atoi(m[2])
		if tail == (year+1)%100 {
			return date(year, time.April, 1), date(year+1, time.March, 31), nil
		}
	}
	return time.Time{}, time.Time{}, &Error{Code: CodeInvalidPeriod}
}

// QuarterOf is the financial-year quarter holding the business day: 1 is April
// to June, 4 is January to March.
func QuarterOf(day time.Time) (start, end time.Time, n int) {
	first := time.Month((int(day.Month())-1)/3*3 + 1)
	start = date(day.Year(), first, 1)
	n = (int(first)+8)%12/3 + 1
	return start, start.AddDate(0, 3, -1), n
}

// Previous is the period of the same number of days ending the day before p starts.
func (p Period) Previous() Period {
	to := p.From.AddDate(0, 0, -1)
	return Period{From: to.AddDate(0, 0, -int(p.To.Sub(p.From)/(24*time.Hour))), To: to}
}

// PreviousYear is the same dates a year earlier; 29 February becomes 28 February,
// and a period of whole months stays whole months.
func (p Period) PreviousYear() Period {
	back := func(d time.Time) time.Time {
		out := d.AddDate(-1, 0, 0)
		if out.Month() != d.Month() {
			out = out.AddDate(0, 0, -1)
		}
		return out
	}
	to := back(p.To)
	if p.From.Day() == 1 && p.To.AddDate(0, 0, 1).Day() == 1 {
		to = p.To.AddDate(0, 0, 1).AddDate(-1, 0, -1)
	}
	return Period{From: back(p.From), To: to}
}
