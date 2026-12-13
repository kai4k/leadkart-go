package command

import (
	"errors"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// ----- Handler errors --------------------------------------------------------

// ErrInvalidCredentials is the SINGLE error returned for every
// authentication-failure path: unknown email, wrong password, no
// Active Membership. Identical shape defeats user
// enumeration per OWASP "Authentication Cheat Sheet" + RFC 6749 §5.2.
var ErrInvalidCredentials = errors.New("login: invalid credentials")

// ErrAccountSuspended is returned by login when the password was verified and the
// person is deactivated or globally suspended ([person.Person.MaySignIn] is false).
// Like [ErrTenantSuspended] it is only ever returned AFTER the password check, so it
// tells someone who does not know the password nothing: a wrong password for the same
// person still answers [ErrInvalidCredentials], and counts exactly like one for an
// unknown email (the phantom counter).
var ErrAccountSuspended = errors.New("login: account suspended")

// ErrMembershipSwitchedOff is returned by login when the password matched no Active membership's
// login but matched a switched-off (Inactive) one's (review M7; ADR 0079 amendment): they are told
// so, instead of a wrong-password countdown they would retry into a lockout, and the attempt does
// not count. Like [ErrAccountSuspended] it is only ever returned AFTER the password check, so it
// tells someone who does not know the password nothing. A membership that has left is never
// checked: its password keeps the ordinary refusal.
var ErrMembershipSwitchedOff = errors.New("login: switched off in every company")

// invalidCredentialsError is [ErrInvalidCredentials] together with how many more wrong
// passwords the address may try before the pause. Every refusal that carries one
// computes it from the counter rows it just wrote (each login it was tried on, the
// fewest tries left among those not locked; or the phantom row of an address with no
// usable account), so the countdown is the same for every address. Callers branch with
// errors.Is(err, ErrInvalidCredentials).
type invalidCredentialsError struct{ attemptsLeft int }

func (e *invalidCredentialsError) Error() string        { return ErrInvalidCredentials.Error() }
func (e *invalidCredentialsError) Unwrap() error        { return ErrInvalidCredentials }
func (e *invalidCredentialsError) Is(target error) bool { return target == ErrInvalidCredentials }

// newInvalidCredentials is the refusal of an attempt that left failed consecutive
// failures on the counter. A 401 is never the attempt that locks, so the number left
// is at least one; the floor at zero only guards a counter that says otherwise.
func newInvalidCredentials(failed int) error {
	return &invalidCredentialsError{attemptsLeft: max(person.MaxFailedLogins-failed, 0)}
}

// AttemptsLeftFromError extracts the tries left before the pause from an
// [ErrInvalidCredentials] answer of [LoginHandler.Handle]. The second result is false
// when the error carries none (every refusal that is not a counted failed attempt).
func AttemptsLeftFromError(err error) (int, bool) {
	var ie *invalidCredentialsError
	if errors.As(err, &ie) {
		return ie.attemptsLeft, true
	}
	return 0, false
}

// ErrTenantSuspended is returned by login when the password was verified and the
// person's tenant is suspended: the members of a suspended company cannot sign in.
// It is only ever returned AFTER the password check, so it tells someone who does
// not know the password nothing (a wrong password or an unknown email still answers
// [ErrInvalidCredentials]). Refresh wraps it together with [ErrRefreshRejected].
var ErrTenantSuspended = errors.New("tenant suspended")

// ErrTenantNotActive is returned by login when the password was verified and the
// person's company is neither active nor suspended: it is pending. Owner ruling 2026-11-21: "If a Company is not Active no one
// can login from that org." Like [ErrTenantSuspended] it is only ever returned AFTER
// the password check. Refresh wraps it together with [ErrRefreshRejected].
var ErrTenantNotActive = errors.New("tenant not active")

// ErrTemporaryPasswordExpired is the answer to the right password when it is an
// admin-issued temporary one whose lifetime is over (ADR 0078): 403
// temporary_password_expired, like the other refusals after a verified password; the
// admin resets it again.
var ErrTemporaryPasswordExpired = errors.New("login: the temporary password has expired")

// ErrAccountLocked surfaces when every login the password was tried on (each current
// membership's with a password, ADR 0079 amendment fix round 1: the lock is per login)
// hit the [person.MaxFailedLogins] threshold within [person.LockoutWindow] and is inside
// the [person.LockoutDuration] cool-off; Retry-After names the earliest to reopen. HTTP layer
// maps to 423 Locked (RFC 4918 §11.3) + Retry-After header per ADR
// 0053. Per OWASP Authentication Cheat Sheet 2025 §7.7: locked-account
// surface IS distinguishable from invalid_credentials — the user-
// facing UX needs to direct them to "wait + retry" instead of "try a
// different password". That is only safe because every attempt without a
// usable account runs a phantom lockout counter with the same thresholds
// (ADR 0068 D12): ten probes against an unknown email lock exactly like ten
// against a real one, so a 423 reveals nothing about which emails exist.
var ErrAccountLocked = errors.New("login: account locked")

// LockedUntilFromError extracts the lockout-expiry timestamp from an
// [ErrAccountLocked] error chain. Returns zero when the error is not
// a lockout. Used by the HTTP layer to compute the Retry-After header.
func LockedUntilFromError(err error) time.Time {
	var le *lockedError
	if errors.As(err, &le) {
		return le.lockedUntil
	}
	return time.Time{}
}

// lockedError wraps [ErrAccountLocked] with the LockedUntil timestamp
// so the HTTP layer can populate Retry-After without re-loading the
// Person. Internal — callers branch via errors.Is(err, ErrAccountLocked).
type lockedError struct {
	lockedUntil time.Time
	// asOf is the instant the handler decided the lock at: Retry-After counts from it, so the HTTP
	// layer reads no clock of its own.
	asOf time.Time
}

func (e *lockedError) Error() string        { return ErrAccountLocked.Error() }
func (e *lockedError) Unwrap() error        { return ErrAccountLocked }
func (e *lockedError) Is(target error) bool { return target == ErrAccountLocked }
func newLockedError(lockedUntil, asOf time.Time) *lockedError {
	return &lockedError{lockedUntil: lockedUntil, asOf: asOf}
}

// LockedAsOfFromError is the instant the lockout was decided at (the handler's clock), the origin of
// the Retry-After countdown. Zero when err is not a lockout.
func LockedAsOfFromError(err error) time.Time {
	var le *lockedError
	if errors.As(err, &le) {
		return le.asOf
	}
	return time.Time{}
}

// attemptRefusal is the answer of a registered attempt that opens no session: [login.RefusalOf]
// from what its registration wrote on each login, as the error the HTTP layer maps (423 with the
// reopening time, else 401 with the countdown).
func attemptRefusal(outs map[membership.ID]person.LockoutOutcome, now time.Time) error {
	r := login.RefusalOf(outs, now)
	if r.Locked() {
		return newLockedError(r.LockedUntil, now)
	}
	return newInvalidCredentials(r.Failed)
}
