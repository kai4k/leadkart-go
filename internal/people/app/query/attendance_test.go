package query_test

import (
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/people/app/query"
	"github.com/leadkart/leadkart-go/internal/people/domain/attendance/attendancetest"
)

// 20:00 UTC on 20 December 2026 is already Monday the 21st at +05:30, and nothing is recorded yet.
func TestTodayHandlerNotStartedOnTheBusinessDay(t *testing.T) {
	t.Parallel()
	r := &ranged{}
	now := func() time.Time { return time.Date(2026, 12, 20, 20, 0, 0, 0, time.UTC) }
	v, err := query.NewTodayHandler(attendancetest.NewFakeRepository(), defaultPolicy{}, r, now, 330).Handle(t.Context(), query.TodayQuery{TenantID: "t", Member: "m"})
	if err != nil || v.State != query.StateNotStarted || v.BusinessDate.Day() != 21 || v.WeeklyOff {
		t.Fatalf("today: %v %+v", err, v)
	}
}
