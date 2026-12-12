package login_test

import (
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

func TestRefusalOf_LockedBeatsAttemptsLeft(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	soon, later := now.Add(5*time.Minute), now.Add(10*time.Minute)
	locked := func(until time.Time) person.LockoutOutcome {
		return person.LockoutOutcome{FailedCount: person.MaxFailedLogins, LockedUntil: until}
	}
	cases := []struct {
		name       string
		outs       map[membership.ID]person.LockoutOutcome
		wantLocked bool
		wantUntil  time.Time
		wantFailed int
	}{
		{"every login locked: the earliest reopening", map[membership.ID]person.LockoutOutcome{"a": locked(later), "b": locked(soon)}, true, soon, 0},
		{"one login still open: the fewest tries left, not locked", map[membership.ID]person.LockoutOutcome{"a": locked(soon), "b": {FailedCount: 3}, "c": {FailedCount: 7}}, false, time.Time{}, 7},
		{"an expired lock is open", map[membership.ID]person.LockoutOutcome{"a": locked(now.Add(-time.Second))}, false, time.Time{}, person.MaxFailedLogins},
		{"no outcome at all: a first attempt", nil, false, time.Time{}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := login.RefusalOf(tc.outs, now)
			if got.Locked() != tc.wantLocked || !got.LockedUntil.Equal(tc.wantUntil) || got.Failed != tc.wantFailed {
				t.Fatalf("RefusalOf = %+v, want locked=%v until=%v failed=%d", got, tc.wantLocked, tc.wantUntil, tc.wantFailed)
			}
		})
	}
}
