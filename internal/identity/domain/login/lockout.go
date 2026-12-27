package login

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// The failed-attempt counter and lock are the login's (ADR 0079 amendment, fix round 1, C1 + I4):
// an attempt no current login accepts counts against every current login it was tried on (one a
// login accepts counts against none: fix round 2, [Login.RevertFailedLogin]), a lock blocks that login
// only, and the counter is cleared only by that login's own successful sign-in or by its
// company's admin reset (or a fresh password issued to it). A browser that signed in before
// counts apart (the known browser, [DeviceCountProvider]); this counter is the unknown browsers'. The
// policy (thresholds, window, duration) is [person.MaxFailedLogins], [person.LockoutWindow] and
// [person.LockoutDuration], shared with the phantom counter of an address with no usable account;
// the rule is [Counter]'s.

// FailedLoginCount returns the current sliding-window failure count. Reset to 0 by a successful
// sign-in of this login, by an admin-issued password, or when [person.LockoutWindow] elapses since
// [Login.LastFailedLoginAt].
func (l *Login) FailedLoginCount() int { return l.count.Failed() }

// LockedUntil returns the lock expiry; zero when never locked or after a clear. [Login.IsLocked]
// is the predicate.
func (l *Login) LockedUntil() time.Time { return l.count.LockedUntil() }

// LastFailedLoginAt returns the time of the most recent failed attempt; zero when the count is 0.
func (l *Login) LastFailedLoginAt() time.Time { return l.count.State().LastFailedAt }

// IsLocked reports whether the login is locked at now.
func (l *Login) IsLocked(now time.Time) bool { return l.count.IsLocked(now) }

// RegisterFailedLogin records a failed attempt and applies the NIST 800-63B §5.2.2 rule
// ([Counter.Register], the policy the repository's atomic statement implements; a parity test pins
// the two). Reaching [person.MaxFailedLogins] while not locked locks for [person.LockoutDuration]
// and records [AccountLockedEvent].
//
// The stamp does not rotate: a failed attempt is not a credential change. NOT idempotent.
func (l *Login) RegisterFailedLogin(now time.Time) {
	l.RegisterFailedLoginUnder(StandardLockoutPolicy(), now)
}

// RegisterFailedLoginUnder is [Login.RegisterFailedLogin] under p: the rule the repository's atomic
// statement implements for the same p.
func (l *Login) RegisterFailedLoginUnder(p LockoutPolicy, now time.Time) {
	if l.count.Register(p, now) {
		l.recordEvent(AccountLockedEvent{Owner: l.Owner(), LockedUntil: l.count.LockedUntil(), FailedCount: l.count.Failed(), At: now})
	}
}

// PasswordSettled reports whether a password set at setAt was set before the lockout window of an
// attempt at at began (ADR 0079 amendment fix round 3, N1). Only a settled password's acceptance
// undoes the count an attempt put on the person's other logins: whoever controls a company's
// password could otherwise set it to each guess in turn and have every guess tested against
// another company's login for free. A zero setAt (unknown) is never settled (fails safe).
func PasswordSettled(setAt, at time.Time) bool {
	return !setAt.IsZero() && !setAt.After(at.Add(-person.LockoutWindow))
}

// RevertFailedLogin undoes what the attempt registered at at (outcome registered) on this login,
// because another login of the person accepted the password with a settled password
// ([PasswordSettled]; ADR 0079 amendment fix rounds 2 and 3): [Counter.Revert]. A lock this attempt
// set itself is lifted and [AccountUnlockedEvent] recorded at now, closing the lock's own event. The policy the repository's atomic statement implements (a
// parity test pins the two). NOT idempotent.
func (l *Login) RevertFailedLogin(registered person.LockoutOutcome, at, now time.Time) {
	lifted := registered.JustLocked && l.count.LockedUntil().Equal(registered.LockedUntil)
	l.count.Revert(registered, at)
	if lifted {
		l.recordEvent(AccountUnlockedEvent{Owner: l.Owner(), At: now.UTC()})
	}
}

// RegisterSuccessfulLogin clears the counter and the lock after this login's own password
// verified. Records [AccountUnlockedEvent] when there were failures or a lock to clear.
// Idempotent on a clean login.
func (l *Login) RegisterSuccessfulLogin(now time.Time) {
	if l.count.Clear() {
		l.recordEvent(AccountUnlockedEvent{Owner: l.Owner(), At: now.UTC()})
	}
}

// clearLockout resets the counter and the lock; reports whether there was anything to clear.
func (l *Login) clearLockout() bool { return l.count.Clear() }

// PullDeviceReset reports, once, that an admin-issued password cleared this login's own count: the
// repository then clears every known browser's count of this login in the same transaction (the
// company's admin reset clears the login's own count and all its device counts, never another
// login's).
func (l *Login) PullDeviceReset() bool {
	r := l.deviceReset
	l.deviceReset = false
	return r
}
