package query

import (
	"context"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/analytics/domain/activity"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

func TestAchieved_CountsTheLastDayOfThePeriod(t *testing.T) {
	t.Parallel()
	call := func(key string, at time.Time) activity.Fact {
		return activity.Fact{Kind: activity.KindCall, Key: key, MemberID: "m", At: at}
	}
	h := GetActivityTargetsHandler{
		facts: dayFacts{facts: []activity.Fact{
			call("last", time.Date(2026, 5, 31, 12, 0, 0, 0, time.UTC)),
			call("next", time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)),
		}},
		offset: func(context.Context, tenancy.ID) (int, error) { return 0, nil },
		now:    func() time.Time { return time.Date(2026, 6, 2, 0, 0, 0, 0, time.UTC) },
	}
	got, err := h.achieved(t.Context(), "t", time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || got["m"].Calls != 1 {
		t.Fatalf("calls = %d (err %v), want 1: the 31st in, 1 June out", got["m"].Calls, err)
	}
}

func TestParsePeriod(t *testing.T) {
	t.Parallel()
	for in, first := range map[string]string{"2026-05": "2026-05", "2026-Q1": "2026-04", "2026-Q3": "2026-10", "2026-Q4": "2027-01"} {
		months, err := parsePeriod(in)
		if err != nil || months[0].Format("2006-01") != first {
			t.Errorf("parsePeriod(%q) = %v, %v; want first month %s", in, months, err, first)
		}
	}
	for _, bad := range []string{"", "2026", "2026-13", "2026-Q0", "2026-Q5", "26-Q1"} {
		if _, err := parsePeriod(bad); err == nil {
			t.Errorf("parsePeriod(%q) passed", bad)
		}
	}
}
