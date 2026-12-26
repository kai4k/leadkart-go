package reportperiod_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
)

func day(t *testing.T, s string) time.Time {
	t.Helper()
	d, err := time.Parse(time.DateOnly, s)
	require.NoError(t, err)
	return d
}

func TestParse_ValidatesEachSide(t *testing.T) {
	t.Parallel()
	bad := []string{reportperiod.CodeInvalidPeriod}
	for name, c := range map[string]struct {
		from, to, code string
		fields         map[string][]string
	}{
		"missing from":   {from: "", to: "2026-04-01", code: reportperiod.CodeInvalidPeriod, fields: map[string][]string{"from": bad}},
		"missing both":   {code: reportperiod.CodeInvalidPeriod, fields: map[string][]string{"from": bad, "to": bad}},
		"no such day":    {from: "2026-02-30", to: "2026-03-01", code: reportperiod.CodeInvalidPeriod, fields: map[string][]string{"from": bad}},
		"bad to":         {from: "2026-03-01", to: "31-03-2026", code: reportperiod.CodeInvalidPeriod, fields: map[string][]string{"to": bad}},
		"to before from": {from: "2026-04-02", to: "2026-04-01", code: reportperiod.CodeInvalidPeriod, fields: map[string][]string{"from": bad, "to": bad}},
		"367 days":       {from: "2027-04-01", to: "2028-04-01", code: reportperiod.CodePeriodTooLong},
		"a year":         {from: "2026-04-01", to: "2027-03-31"},
		"a leap year":    {from: "2027-04-01", to: "2028-03-31"},
		"one day":        {from: "2026-04-01", to: "2026-04-01"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, err := reportperiod.Parse(c.from, c.to)
			if c.code == "" {
				require.Nil(t, err)
				assert.Equal(t, day(t, c.from), p.From)
				assert.Equal(t, day(t, c.to), p.To)
				return
			}
			require.NotNil(t, err)
			assert.Equal(t, c.code, err.Code)
			assert.Equal(t, c.fields, err.Fields)
		})
	}
}

func TestPeriod_InstantsAreTheIndianBusinessDays(t *testing.T) {
	t.Parallel()
	p := reportperiod.Period{From: day(t, "2026-11-01"), To: day(t, "2026-11-30")}
	start, end := p.Instants(330)
	assert.Equal(t, "2026-10-31T18:30:00Z", start.UTC().Format(time.RFC3339))
	assert.Equal(t, "2026-11-30T18:30:00Z", end.UTC().Format(time.RFC3339))
}

func TestReturnPeriod_MonthOrFYQuarterOnly(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ from, to, want string }{
		{"2026-11-01", "2026-11-30", "112026"},
		{"2026-10-01", "2026-12-31", "122026"},
		{"2027-01-01", "2027-03-31", "032027"},
		{"2028-02-01", "2028-02-29", "022028"},
		{"2026-11-01", "2026-12-31", ""},
		{"2026-11-02", "2026-11-30", ""},
		{"2026-05-01", "2026-07-31", ""},
	} {
		fp, err := reportperiod.ReturnPeriod(reportperiod.Period{From: day(t, c.from), To: day(t, c.to)})
		if c.want == "" {
			require.NotNil(t, err, "%s..%s", c.from, c.to)
			assert.Equal(t, reportperiod.CodeInvalidReturnPeriod, err.Code)
			continue
		}
		require.Nil(t, err, "%s..%s", c.from, c.to)
		assert.Equal(t, c.want, fp)
	}
}

func TestQuarterOf_EachQuarterAndBoundaries(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		day, start, end string
		n               int
	}{
		{"2026-04-01", "2026-04-01", "2026-06-30", 1},
		{"2026-06-30", "2026-04-01", "2026-06-30", 1},
		{"2026-07-01", "2026-07-01", "2026-09-30", 2},
		{"2026-12-31", "2026-10-01", "2026-12-31", 3},
		{"2027-01-01", "2027-01-01", "2027-03-31", 4},
		{"2027-03-31", "2027-01-01", "2027-03-31", 4},
	} {
		start, end, n := reportperiod.QuarterOf(day(t, c.day))
		assert.Equal(t, day(t, c.start), start, c.day)
		assert.Equal(t, day(t, c.end), end, c.day)
		assert.Equal(t, c.n, n, c.day)
	}
}

func TestFinancialYearOf_AndParse(t *testing.T) {
	t.Parallel()
	start, end, label := reportperiod.FinancialYearOf(day(t, "2027-03-31"))
	assert.Equal(t, "2026-27", label)
	assert.Equal(t, day(t, "2026-04-01"), start)
	assert.Equal(t, day(t, "2027-03-31"), end)
	_, _, label = reportperiod.FinancialYearOf(day(t, "2027-04-01"))
	assert.Equal(t, "2027-28", label)

	start, end, err := reportperiod.ParseFinancialYear("2026-27")
	require.Nil(t, err)
	assert.Equal(t, day(t, "2026-04-01"), start)
	assert.Equal(t, day(t, "2027-03-31"), end)
	for _, raw := range []string{"2026-28", "26-27", "", "2026-2027", "+026-27"} {
		_, _, err := reportperiod.ParseFinancialYear(raw)
		require.NotNil(t, err, raw)
		assert.Equal(t, reportperiod.CodeInvalidPeriod, err.Code, raw)
	}
}

func TestPeriod_ComparedPeriods(t *testing.T) {
	t.Parallel()
	day := func(s string) time.Time {
		d, err := time.Parse(time.DateOnly, s)
		require.NoError(t, err)
		return d
	}
	p := reportperiod.Period{From: day("2028-02-29"), To: day("2028-03-02")}
	assert.Equal(t, reportperiod.Period{From: day("2028-02-26"), To: day("2028-02-28")}, p.Previous())
	assert.Equal(t, reportperiod.Period{From: day("2027-02-28"), To: day("2027-03-02")}, p.PreviousYear())
	feb := reportperiod.Period{From: day("2029-02-01"), To: day("2029-02-28")}
	assert.Equal(t, reportperiod.Period{From: day("2028-02-01"), To: day("2028-02-29")}, feb.PreviousYear())
	lastDay := reportperiod.Period{From: day("2029-02-28"), To: day("2029-02-28")}
	assert.Equal(t, reportperiod.Period{From: day("2028-02-28"), To: day("2028-02-28")}, lastDay.PreviousYear())
}
