package workdaypolicy_test

import (
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/people/domain/workdaypolicy"
)

func TestCalendar_Kind(t *testing.T) {
	t.Parallel()
	policy := workdaypolicy.Defaults()
	policy.SaturdayOffWeeks = []int{2, 4}
	c := workdaypolicy.Calendar{Policy: policy, Holidays: map[string]string{"2027-01-26": "Republic Day"}}
	for date, want := range map[string]workdaypolicy.DayKind{
		"2027-01-26": workdaypolicy.Holiday,
		"2027-01-03": workdaypolicy.WeeklyOff, // Sunday
		"2027-01-09": workdaypolicy.WeeklyOff, // 2nd Saturday
		"2027-01-16": workdaypolicy.Working,   // 3rd Saturday
		"2027-01-23": workdaypolicy.WeeklyOff, // 4th Saturday
		"2027-01-04": workdaypolicy.Working,
	} {
		d, err := time.Parse(time.DateOnly, date)
		if err != nil {
			t.Fatal(err)
		}
		if got := c.Kind(d); got != want {
			t.Errorf("%s = %s, want %s", date, got, want)
		}
	}
}
