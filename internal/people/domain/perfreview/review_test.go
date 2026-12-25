package perfreview

import (
	"errors"
	"testing"
	"time"
)

func TestReviewLifecycle(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 5, 20, 0, 0, 0, 0, time.UTC)
	must := func(got, want error) {
		t.Helper()
		if !errors.Is(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	_, err := New("r", "t", "m", "m", day, day, Content{}, day)
	must(err, ErrSelfDecision)
	_, err = New("r", "t", "m", "boss", day.AddDate(0, 1, 0), day, Content{}, day)
	must(err, ErrPeriodInFuture)
	r, err := New("r", "t", "m", "boss", day, day, Content{}, day)
	must(err, nil)
	must(r.Acknowledge("m", "", day), ErrNotFound)
	if _, err = r.Share(day); err != nil {
		t.Fatal(err)
	}
	must(r.Edit(Content{Goals: "g"}, day), nil)
	must(r.Acknowledge("boss", "", day), ErrNotFound)
	must(r.Acknowledge("m", "ok", day), nil)
	must(r.Edit(Content{}, day), ErrAcknowledged)
	if s := r.Snapshot(); s.AmendedAt.IsZero() || len(r.PullEvents()) != 2 {
		t.Fatalf("snapshot %+v", s)
	}
}
