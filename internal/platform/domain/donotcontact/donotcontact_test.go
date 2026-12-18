package donotcontact_test

import (
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/platform/domain/donotcontact"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

const (
	mobile  = "+919876543210"
	agentID = unverifiedcontact.MembershipID("01900000-0000-7000-8000-000000000010")
	viaID   = unverifiedcontact.ID("01900000-0000-7000-8000-000000000020")
)

var now = time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)

func newNumber(t *testing.T) *donotcontact.Number {
	t.Helper()
	n, err := donotcontact.New(donotcontact.ID(mobile))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestChange_MovesTheVersionAndRecordsTheEventOnce(t *testing.T) {
	t.Parallel()
	n := newNumber(t)
	if n.On() || n.Version() != 0 {
		t.Fatalf("a number never marked = on %v at version %d, want off at 0", n.On(), n.Version())
	}
	for i, step := range []struct {
		on      bool
		reason  string
		changed bool
		version int64
	}{
		{true, "asked us to stop", true, 1},
		{true, "again", false, 1}, // the mark it already has: nothing changes, nothing is recorded
		{false, "they called back", true, 2},
		{true, "asked again", true, 3},
	} {
		changed, err := n.Change(step.on, step.reason, agentID, viaID, now.Add(time.Duration(i)*time.Minute))
		if err != nil || changed != step.changed || n.Version() != step.version || n.On() != step.on {
			t.Fatalf("step %d: changed %v, version %d, on %v, err %v; want %v, %d, %v", i, changed, n.Version(), n.On(), err, step.changed, step.version, step.on)
		}
	}
	evs := n.PullEvents()
	if len(evs) != 3 {
		t.Fatalf("events = %d, want 3 (the repeated mark records none)", len(evs))
	}
	last, ok := evs[2].(donotcontact.ChangedEvent)
	if !ok || last.Version != 3 || !last.On || last.Mobile != mobile || last.ViaContactID != viaID {
		t.Errorf("last event = %#v, want version 3, on, the number and the contact", evs[2])
	}
	if n.Reason() != "asked again" {
		t.Errorf("reason = %q, want the last change's", n.Reason())
	}
}

func TestChange_RefusesWhatIsNotAMark(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		reason string
		by     unverifiedcontact.MembershipID
		now    time.Time
	}{
		"blank reason":  {"  ", agentID, now},
		"long reason":   {string(make([]byte, 501)), agentID, now},
		"no member":     {"x", "", now},
		"no time":       {"x", agentID, time.Time{}},
		"member not id": {"x", "not-a-uuid", now},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newNumber(t)
			if _, err := n.Change(true, c.reason, c.by, viaID, c.now); !errors.Is(err, donotcontact.ErrInvalid) {
				t.Errorf("Change = %v, want ErrInvalid", err)
			}
			if n.On() || n.Version() != 0 || len(n.PullEvents()) != 0 {
				t.Error("a refused change moved the mark")
			}
		})
	}
}

func TestNew_NeedsANumber(t *testing.T) {
	t.Parallel()
	if _, err := donotcontact.New(" "); !errors.Is(err, donotcontact.ErrInvalid) {
		t.Errorf("New(blank) = %v, want ErrInvalid", err)
	}
}
