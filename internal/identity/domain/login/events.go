package login

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// Event is the SEALED marker interface for Login domain events. Wire versioning lives in
// integrationevents.*V1: the mapper type-switches on these structs.
type Event interface {
	isLoginEvent()
}

// PasswordChangedEvent fires whenever the membership's password changes (the member's own change,
// an admin's reset, an initial or temporary password): the security signal. The stamp-cache
// subscriber evicts the person's session guard and the family subscriber ends the sessions of
// this company only.
type PasswordChangedEvent struct {
	Owner Owner
	At    time.Time
}

func (PasswordChangedEvent) isLoginEvent() {}

// PasswordResetByAdminEvent fires when [Login.ResetPasswordByAdmin] issues a temporary password
// (ADR 0078): who reset which membership's password and when, never the value.
type PasswordResetByAdminEvent struct {
	Owner Owner
	By    person.ID
	At    time.Time
}

func (PasswordResetByAdminEvent) isLoginEvent() {}

// InitialPasswordIssuedEvent fires when [Login.IssueInitialPassword] gives the membership its
// password (adding, registration, activation, reactivation): whose, who issued it (empty By: no
// person behind the call), when; never the value.
type InitialPasswordIssuedEvent struct {
	Owner Owner
	By    person.ID
	At    time.Time
}

func (InitialPasswordIssuedEvent) isLoginEvent() {}

// SecurityStampRotatedEvent fires when [Login.RotateSecurityStamp] ends the membership's access
// tokens (an authority fact changed). Reason is the stable audit label.
type SecurityStampRotatedEvent struct {
	Owner  Owner
	Reason string
	At     time.Time
}

func (SecurityStampRotatedEvent) isLoginEvent() {}

// AccountLockedEvent fires when [Login.RegisterFailedLogin] (or the repository's atomic statement)
// crosses [person.MaxFailedLogins] and locks this login until LockedUntil (NIST 800-63B §5.2.2):
// SIEM correlates it with the caller. No session ends; the lock expires by itself.
type AccountLockedEvent struct {
	Owner       Owner
	LockedUntil time.Time
	FailedCount int
	At          time.Time
}

func (AccountLockedEvent) isLoginEvent() {}

// AccountUnlockedEvent fires when this login's counter or lock is cleared after failures: its own
// successful sign-in, an admin-issued password, or the undo of the attempt that locked it. Closes the SIEM correlation window.
type AccountUnlockedEvent struct {
	Owner Owner
	At    time.Time
}

func (AccountUnlockedEvent) isLoginEvent() {}
