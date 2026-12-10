package login

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// The failed-attempt counter and lock are the login's (ADR 0079 amendment, fix round 1, C1 + I4):
// an attempt no current login accepts counts against every current login it was tried on (one a
// login accepts counts against none: fix round 2, [Login.RevertFailedLogin]), a lock blocks that login
// only, and the counter is cleared only by that login's own successful sign-in or by its
// company's admin reset (or a fresh password issued to it). The policy (thresholds, window,
// duration) is [person.MaxFailedLogins], [person.LockoutWindow] and [person.LockoutDuration],
// shared with the phantom counter of an address with no usable account.

// FailedLoginCount returns the current sliding-window failure count. Reset to 0 by a successful
// sign-in of this login, by an admin-issued password, or when [person.LockoutWindow] elapses since
// [Login.LastFailedLoginAt].
func (l *Login) FailedLoginCount() int { return l.failedLoginCount }

// LockedUntil returns the lock expiry; zero when never locked or after a clear. [Login.IsLocked]
// is the predicate.
func (l *Login) LockedUntil() time.Time { return l.lockedUntil }

// LastFailedLoginAt returns the time of the most recent failed attempt; zero when the count is 0.
func (l *Login) LastFailedLoginAt() time.Time { return l.lastFailedLoginAt }

// IsLocked reports whether the login is locked at now.
func (l *Login) IsLocked(now time.Time) bool {
	return !l.lockedUntil.IsZero() && now.Before(l.lockedUntil)
}

// RegisterFailedLogin records a failed attempt and applies the NIST 800-63B §5.2.2 rule (the
// policy the repository's atomic statement implements; a parity test pins the two):
//   - a failure more than [person.LockoutWindow] after the last one starts a fresh window (count
//     1), clearing an expired lock;
//   - otherwise the count goes up;
//   - reaching [person.MaxFailedLogins] while not locked locks for [person.LockoutDuration] and
//     records [AccountLockedEvent].
//
// The stamp does not rotate: a failed attempt is not a credential change. NOT idempotent.
func (l *Login) RegisterFailedLogin(now time.Time) {
	if !l.lastFailedLoginAt.IsZero() && now.Sub(l.lastFailedLoginAt) > person.LockoutWindow {
		l.failedLoginCount = 0
		if !l.lockedUntil.IsZero() && !now.Before(l.lockedUntil) {
			l.lockedUntil = time.Time{}
		}
	}
	l.failedLoginCount++
	l.lastFailedLoginAt = now
	// Gate on !IsLocked(now), not lockedUntil.IsZero(): an expired lock must still allow re-locking.
	if l.failedLoginCount >= person.MaxFailedLogins && !l.IsLocked(now) {
		l.lockedUntil = now.Add(person.LockoutDuration)
		l.recordEvent(AccountLockedEvent{Owner: l.Owner(), LockedUntil: l.lockedUntil, FailedCount: l.failedLoginCount, At: now})
	}
}

// RevertFailedLogin undoes what the attempt registered at at (outcome registered) on this login,
// because another login of the person accepted the password (ADR 0079 amendment fix round 2: an
// attempt counts as a failure only when no current login accepts it). When the row is still what
// the attempt wrote, it goes back to registered.Before exactly; when a later failure has counted
// since, only this attempt's one is taken off (never below zero) and the later failure's time
// stays. A lock this attempt set itself (registered.JustLocked) is lifted, back to the lock before
// it, recording [AccountUnlockedEvent]; anyone else's lock stays. The policy the repository's
// atomic statement implements (a parity test pins the two). NOT idempotent.
func (l *Login) RevertFailedLogin(registered person.LockoutOutcome, at time.Time) {
	if l.failedLoginCount == registered.FailedCount && l.lastFailedLoginAt.Equal(at) {
		l.failedLoginCount = registered.Before.FailedCount
		l.lastFailedLoginAt = registered.Before.LastFailedAt
	} else {
		l.failedLoginCount = max(l.failedLoginCount-1, 0)
	}
	if registered.JustLocked && l.lockedUntil.Equal(registered.LockedUntil) {
		l.lockedUntil = registered.Before.LockedUntil
		l.recordEvent(AccountUnlockedEvent{Owner: l.Owner(), At: at.UTC()})
	}
}

// RegisterSuccessfulLogin clears the counter and the lock after this login's own password
// verified. Records [AccountUnlockedEvent] when there were failures or a lock to clear.
// Idempotent on a clean login.
func (l *Login) RegisterSuccessfulLogin(now time.Time) {
	if l.clearLockout() {
		l.recordEvent(AccountUnlockedEvent{Owner: l.Owner(), At: now.UTC()})
	}
}

// clearLockout resets the counter and the lock; reports whether there was anything to clear.
func (l *Login) clearLockout() bool {
	had := l.failedLoginCount > 0 || !l.lockedUntil.IsZero()
	l.failedLoginCount = 0
	l.lockedUntil = time.Time{}
	l.lastFailedLoginAt = time.Time{}
	return had
}
