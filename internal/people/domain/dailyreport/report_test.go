package dailyreport

import (
	"errors"
	"testing"
	"time"
)

func TestReportLifecycle(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 5, 20, 0, 0, 0, 0, time.UTC)
	now := day.Add(12 * time.Hour)
	for _, date := range []time.Time{day.AddDate(0, 0, 1), day.AddDate(0, 0, -8)} {
		if _, err := New("r", "t", "m", date, day, "", "", now); !errors.Is(err, ErrDateOutOfRange) {
			t.Fatalf("date %s: %v", date, err)
		}
	}
	r, err := New("r", "t", "m", day.AddDate(0, 0, -7), day, "n", "p", now)
	if err != nil {
		t.Fatal(err)
	}
	must := func(got, want error) {
		t.Helper()
		if !errors.Is(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	must(r.Approve("boss", "", now), ErrNotSubmitted)
	must(r.Submit(Counts{Calls: 3}, "boss", now), nil)
	must(r.Edit("x", "y", now), ErrNotEditable)
	must(r.Approve("m", "", now), ErrSelfDecision)
	must(r.Return("boss", "  ", now), ErrComment)
	must(r.Return("boss", "add visits", now), nil)
	must(r.Edit("x", "y", now), nil)
	must(r.Submit(Counts{}, "boss", now), nil)
	must(r.Approve("boss", "ok", now), nil)
	if s := r.Snapshot(); s.State != Approved || len(s.Reviews) != 2 || len(r.PullEvents()) != 4 {
		t.Fatalf("snapshot %+v", s)
	}
}
