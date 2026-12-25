package activitytarget

import (
	"errors"
	"testing"
	"time"
)

func TestPlan_Set(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
	n := func(v int64) *int64 { return &v }
	p, err := New("t", "amy", "2026-04")
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Set(map[string]*int64{Calls: n(10), Orders: n(2)}, 0, "boss", now); err != nil || p.Version() != 1 {
		t.Fatal(err, p.Version())
	}
	var stale *StaleError
	if err := p.Set(map[string]*int64{Calls: n(11)}, 0, "boss", now); !errors.As(err, &stale) || stale.CurrentVersion != 1 {
		t.Fatal("want stale, got", err)
	}
	// the same values again are not a change, even on a stale version
	if err := p.Set(map[string]*int64{Calls: n(10)}, 0, "boss", now); err != nil || p.Version() != 1 {
		t.Fatal(err, p.Version())
	}
	if err := p.Set(map[string]*int64{Orders: nil}, 1, "boss", now); err != nil || len(p.Targets()) != 1 {
		t.Fatal(err, p.Targets())
	}
	for _, bad := range []map[string]*int64{{"x": n(1)}, {Calls: n(-1)}} {
		if err := p.Set(bad, 2, "boss", now); !errors.Is(err, ErrInvalid) {
			t.Fatal("want invalid, got", err)
		}
	}
}
