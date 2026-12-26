package targetplan_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/orders/domain/targetplan"
)

func newPlan(t *testing.T) *targetplan.Plan {
	t.Helper()
	p, err := targetplan.New("11111111-1111-1111-1111-111111111111", targetplan.ID(uuid.NewString()), "22222222-2222-2222-2222-222222222222", "2026-11")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func ptr(v int64) *int64 { return &v }

func TestParsePeriod(t *testing.T) {
	t.Parallel()
	for _, ok := range []string{"2026-01", "2026-12"} {
		if _, err := targetplan.ParsePeriod(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "2026-13", "2026-00", "26-11", "2026-1", "2026-11-01"} {
		if _, err := targetplan.ParsePeriod(bad); !errors.Is(err, targetplan.ErrInvalidPeriod) {
			t.Errorf("%q: err = %v", bad, err)
		}
	}
	p, _ := targetplan.ParsePeriod("2026-12")
	if p.Next() != "2027-01" || p.Prev() != "2026-11" {
		t.Errorf("next/prev = %s/%s", p.Next(), p.Prev())
	}
}

func TestSet(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	p1, p2 := uuid.NewString(), uuid.NewString()
	tests := []struct {
		name        string
		in          targetplan.SetInput
		wantChanged bool
		wantErr     error
	}{
		{"value", targetplan.SetInput{ValuePaise: ptr(65000000), Now: now}, true, nil},
		{"clearing a plan that has nothing is no change", targetplan.SetInput{Now: now}, false, nil},
		{"stale version", targetplan.SetInput{ValuePaise: ptr(1), ExpectedVersion: 3, Now: now}, false, targetplan.ErrVersionConflict},
		{"negative", targetplan.SetInput{ValuePaise: ptr(-1), Now: now}, false, targetplan.ErrInvalidPlan},
		{"zero quantity", targetplan.SetInput{Lines: []targetplan.Line{{ProductID: p1, Quantity: 0}}, Now: now}, false, targetplan.ErrInvalidPlan},
		{"duplicate product", targetplan.SetInput{Lines: []targetplan.Line{{ProductID: p1, Quantity: 1}, {ProductID: p1, Quantity: 2}}, Now: now}, false, targetplan.ErrInvalidPlan},
		{"lines", targetplan.SetInput{Lines: []targetplan.Line{{ProductID: p2, Quantity: 5}, {ProductID: p1, Quantity: 7}}, Now: now}, true, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newPlan(t)
			changed, err := p.Set(tc.in)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if changed != tc.wantChanged {
				t.Fatalf("changed = %v, want %v", changed, tc.wantChanged)
			}
			if changed && (p.Version() != 1 || p.TakeChange() == nil) {
				t.Errorf("version %d, change recorded: want 1 and yes", p.Version())
			}
		})
	}
}

// Review TGR-M4 / M6: the event says whether the money target moved and whether the member is
// still active (the notification reads both); a reason is trimmed and a NUL is refused.
func TestSet_TheEventAndTheReason(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	p := newPlan(t)
	if _, err := p.Set(targetplan.SetInput{ValuePaise: ptr(100), MemberActive: true, Now: now, Change: targetplan.Change{Reason: "  set  "}}); err != nil {
		t.Fatal(err)
	}
	if c := p.TakeChange(); c == nil || c.Reason != "set" {
		t.Errorf("reason kept trimmed: %+v", c)
	}
	ev := p.PullEvents()
	if len(ev) != 1 || !ev[0].ValueChanged() || !ev[0].MemberActive || ev[0].PreviousValuePaise != nil {
		t.Fatalf("first value: %+v", ev)
	}
	if _, err := p.Set(targetplan.SetInput{ValuePaise: ptr(100), ExpectedVersion: 1, Lines: []targetplan.Line{{ProductID: uuid.NewString(), Quantity: 3}}, Now: now}); err != nil {
		t.Fatal(err)
	}
	if ev := p.PullEvents(); len(ev) != 1 || ev[0].ValueChanged() || ev[0].MemberActive {
		t.Errorf("a change of the lines alone, for a leaver: %+v", ev)
	}
	if _, err := p.Set(targetplan.SetInput{ExpectedVersion: 2, Now: now}); err != nil {
		t.Fatal(err)
	}
	if ev := p.PullEvents(); len(ev) != 1 || ev[0].ValueChanged() {
		t.Errorf("a clearing is no new value: %+v", ev)
	}
	if _, err := p.Set(targetplan.SetInput{ValuePaise: ptr(5), ExpectedVersion: 3, Now: now, Change: targetplan.Change{Reason: "a\x00b"}}); !errors.Is(err, textlimit.ErrInvalidCharacters) {
		t.Errorf("NUL reason: %v", err)
	}
	stale := error(&targetplan.StaleError{MembershipID: "m", Period: "2026-11", CurrentVersion: 1})
	if !errors.Is(stale, targetplan.ErrVersionConflict) {
		t.Error("a lost first save is a version conflict")
	}
}

func TestSet_Lifecycle(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	p := newPlan(t)
	if _, err := p.Set(targetplan.SetInput{ValuePaise: ptr(100), Now: now}); err != nil {
		t.Fatal(err)
	}
	// the same plan again is not a change and keeps its version
	if changed, err := p.Set(targetplan.SetInput{ValuePaise: ptr(100), ExpectedVersion: 1, Now: now}); err != nil || changed {
		t.Fatalf("same plan: changed=%v err=%v", changed, err)
	}
	// clearing keeps the plan, nil value, next version
	changed, err := p.Set(targetplan.SetInput{ExpectedVersion: 1, Now: now, Change: targetplan.Change{Reason: "reset"}})
	if err != nil || !changed || p.ValuePaise() != nil || p.Version() != 2 {
		t.Fatalf("clear: changed=%v err=%v value=%v version=%d", changed, err, p.ValuePaise(), p.Version())
	}
	if c := p.TakeChange(); c == nil || c.Reason != "reset" {
		t.Errorf("change = %+v", c)
	}
	if p.TakeChange() != nil {
		t.Error("change taken twice")
	}
}
