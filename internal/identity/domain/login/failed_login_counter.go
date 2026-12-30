package login

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// Counter is one failed-attempt counter and its lock: the rule of NIST 800-63B §5.2.2 that a
// login's own row ([Login]) and a known browser's row ([DeviceCountProvider]) both run, so the two cannot
// drift apart. The repositories' atomic statements implement the same rule in SQL; a parity test
// pins each to this type.
type Counter struct {
	failed       int
	lastFailedAt time.Time
	lockedUntil  time.Time
}

// NewCounter is the counter a stored row holds.
func NewCounter(s person.LockoutState) Counter {
	return Counter{failed: s.FailedCount, lastFailedAt: s.LastFailedAt, lockedUntil: s.LockedUntil}
}

// State is the counter as stored.
func (c Counter) State() person.LockoutState {
	return person.LockoutState{FailedCount: c.failed, LastFailedAt: c.lastFailedAt, LockedUntil: c.lockedUntil}
}

// Failed is the failure count of the sliding window.
func (c Counter) Failed() int { return c.failed }

// LockedUntil is the lock expiry, zero when never locked or after a clear.
func (c Counter) LockedUntil() time.Time { return c.lockedUntil }

// IsLocked reports whether the counter is locked at now.
func (c Counter) IsLocked(now time.Time) bool {
	return !c.lockedUntil.IsZero() && now.Before(c.lockedUntil)
}

// Register records a failed attempt under p and reports whether it is the one that locked:
//   - a failure more than p.Window after the last one starts a fresh window (count 1), clearing an
//     expired lock;
//   - otherwise the count goes up;
//   - reaching p.MaxFailures while not locked locks for p.LockFor.
//
// NOT idempotent.
func (c *Counter) Register(p LockoutPolicy, now time.Time) (justLocked bool) {
	if !c.lastFailedAt.IsZero() && now.Sub(c.lastFailedAt) > p.Window {
		c.failed = 0
		if !c.lockedUntil.IsZero() && !now.Before(c.lockedUntil) {
			c.lockedUntil = time.Time{}
		}
	}
	c.failed++
	c.lastFailedAt = now
	// Gate on !IsLocked(now), not lockedUntil.IsZero(): an expired lock must still allow re-locking.
	if c.failed >= p.MaxFailures && !c.IsLocked(now) {
		c.lockedUntil = now.Add(p.LockFor)
		return true
	}
	return false
}

// Revert undoes what the attempt registered at at (outcome registered): when the row is still what
// the attempt wrote, it goes back to registered.Before exactly; when a later failure has counted
// since, only this attempt's one is taken off (never below zero) and the later failure's time stays.
// A lock this attempt set itself (registered.JustLocked) is lifted, back to the lock before it;
// anyone else's lock stays. NOT idempotent.
func (c *Counter) Revert(registered person.LockoutOutcome, at time.Time) {
	if c.failed == registered.FailedCount && c.lastFailedAt.Equal(at) {
		c.failed = registered.Before.FailedCount
		c.lastFailedAt = registered.Before.LastFailedAt
	} else {
		c.failed = max(c.failed-1, 0)
	}
	if registered.JustLocked && c.lockedUntil.Equal(registered.LockedUntil) {
		c.lockedUntil = registered.Before.LockedUntil
	}
}

// Clear resets the count and the lock; reports whether there was anything to clear.
func (c *Counter) Clear() bool {
	had := c.failed > 0 || !c.lockedUntil.IsZero()
	*c = Counter{}
	return had
}
