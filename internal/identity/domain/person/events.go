package person

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
)

// Event is the SEALED marker interface for Person domain events.
// Sealed via the unexported isPersonEvent() method so only types in
// this package can satisfy it — same shape as role.Event.
//
// Domain events deliberately do NOT carry wire concerns (Topic / V1
// alias / occurred-at-as-method). Wire-versioning lives in
// integrationevents.*V1 per Vernon IDDD ch. 8 ("Domain Events vs.
// Integration Events"): a v2 wire rename must NOT force a domain edit.
// The integration mapper in internal/identity/integrationevents/
// type-switches on these structs and emits the canonical V1 envelope.
type Event interface {
	isPersonEvent()
}

// CreatedEvent fires when a new Person is created via [New].
type CreatedEvent struct {
	PersonID  ID
	Email     email.Address
	FirstName string
	LastName  string
	At        time.Time
}

func (CreatedEvent) isPersonEvent() {}

// PasswordChangedEvent fires when [Person.ChangePassword] is called.
//
// Subscribers (auth, audit, notifications) react to invalidate sessions
// + send "your password was changed" emails per `security.md` canon.
type PasswordChangedEvent struct {
	PersonID ID
	At       time.Time
}

func (PasswordChangedEvent) isPersonEvent() {}

// ProfileUpdatedEvent fires when [Person.UpdateProfile] is called.
//
// Carries the OLD + NEW values so audit subscribers can render
// "Alice Sharma → Alice Sharma-Khan" diffs without re-hydrating the
// aggregate. Per .NET parent's MembershipProfileUpdatedEvent shape
// (with Person fields here, not Membership-tenant-scoped fields).
type ProfileUpdatedEvent struct {
	PersonID     ID
	OldFirstName string
	OldLastName  string
	NewFirstName string
	NewLastName  string
	At           time.Time
}

func (ProfileUpdatedEvent) isPersonEvent() {}

// EmailChangedEvent fires when [Person.ChangeEmail] replaces the sign-in email
// (ADR 0078: an admin's direct edit or an approved request).
//
// SecurityStamp rotates per security.md "SecurityStamp rotation triggers"
// (the `sub` identity is logically rebound); the stamp-cache and family-revocation
// subscribers react to it. By is who applied the change, RequestID the approved
// request (empty for a direct edit); NotifyTenantID and NotifyMembershipID name the
// inbox the Notifications module tells (empty: nobody is told).
type EmailChangedEvent struct {
	PersonID           ID
	OldEmail           email.Address
	NewEmail           email.Address
	By                 ID
	RequestID          string
	NotifyTenantID     string
	NotifyMembershipID string
	At                 time.Time
}

func (EmailChangedEvent) isPersonEvent() {}

// PasswordResetByAdminEvent fires when [Person.ResetPasswordByAdmin] replaces the
// credential with a temporary password (ADR 0078). The audit signal: who reset whose
// password and when, never the value. The sibling [PasswordChangedEvent] is the
// security signal.
type PasswordResetByAdminEvent struct {
	PersonID ID
	By       ID
	At       time.Time
}

func (PasswordResetByAdminEvent) isPersonEvent() {}

// InitialPasswordIssuedEvent fires when [Person.IssueInitialPassword] replaces a returning
// person's credential with the initial password of the company they join (ADR 0078,
// re-review RR-C1). The audit signal: whose credential, by which company and membership, who
// typed it (empty By: no person behind the call), when; never the value. The sibling
// [PasswordChangedEvent] is the security signal.
type InitialPasswordIssuedEvent struct {
	PersonID     ID
	TenantID     string
	MembershipID string
	By           ID
	At           time.Time
}

func (InitialPasswordIssuedEvent) isPersonEvent() {}

// GloballySuspendedEvent fires when [Person.GloballySuspend] is called.
//
// Rare — compliance / fraud / cross-tenant abuse. Subscribers (auth,
// every module's session blacklist) MUST treat the Person as
// completely banned: kill all refresh-token families, block login,
// reject all authenticated calls.
type GloballySuspendedEvent struct {
	PersonID ID
	Reason   string
	At       time.Time
}

func (GloballySuspendedEvent) isPersonEvent() {}

// GlobalSuspensionLiftedEvent fires when [Person.LiftGlobalSuspension]
// reverses a previous global suspension. Subscribers re-enable login
// + remove the SIEM block.
type GlobalSuspensionLiftedEvent struct {
	PersonID ID
	At       time.Time
}

func (GlobalSuspensionLiftedEvent) isPersonEvent() {}

// AccountLockedEvent fires when [Person.RegisterFailedLogin]
// crosses the [MaxFailedLogins] threshold and sets [Person.LockedUntil].
//
// Per NIST 800-63B §5.2.2 + OWASP Authentication Cheat Sheet 2025 §7.4
// brute-force defense — SIEM subscribers correlate the lockout with
// the calling IP / device label to spot enumeration sweeps. Auth
// subscribers do NOT need to revoke refresh-token families on lockout
// (no credential change); the lockout self-expires per LockoutDuration.
type AccountLockedEvent struct {
	PersonID    ID
	LockedUntil time.Time
	FailedCount int
	At          time.Time
}

func (AccountLockedEvent) isPersonEvent() {}

// AccountUnlockedEvent fires when [Person.RegisterSuccessfulLogin]
// runs against a previously-locked OR positive-failure-counter account.
// Marks the recovery; audit + SIEM subscribers use this to close out
// the lockout correlation window.
type AccountUnlockedEvent struct {
	PersonID ID
	At       time.Time
}

func (AccountUnlockedEvent) isPersonEvent() {}

// SessionStartedEvent fires when [Person.StartSession] makes SessionID the person's
// one session (a sign-in; one device at a time). PreviousSessionID is the session it
// replaced (zero for the first): its access tokens are refused from now on and the
// login revoked its refresh family in the same transaction (that revocation, reason
// session_replaced, is the audit row of the device that was signed out). Company is where the
// session opened. Subscribers evict the cached session guard and tell the person's other
// companies they signed in elsewhere.
type SessionStartedEvent struct {
	PersonID          ID
	SessionID         SessionID
	PreviousSessionID SessionID
	Company           SessionCompany
	At                time.Time
}

func (SessionStartedEvent) isPersonEvent() {}

// SessionEndedEvent fires when [Person.EndSession] signs the person out of SessionID,
// their current session (sign-out, revoking that device, signing out everywhere): the
// person has no session until the next sign-in, and the session's access tokens are
// refused from now on. The revocation of its refresh family, in the same transaction,
// is its own audit row. Subscribers evict the cached session guard.
type SessionEndedEvent struct {
	PersonID  ID
	SessionID SessionID
	At        time.Time
}

func (SessionEndedEvent) isPersonEvent() {}

// SecurityStampRotatedEvent fires when [Person.RotateSecurityStamp] ends the
// access tokens minted before an authority change (a role, a permission
// override or the membership status changed) WITHOUT ending the session:
// refresh-token families stay valid, so the next refresh re-mints the token
// from the current facts. Reason is a stable machine label for the audit trail
// (role_assigned, role_revoked, overrides_replaced, deactivated, ...).
//
// Subscribers evict the cached stamp (the 401 stale_token follows on the very
// next request); NONE revokes families — that is what distinguishes it from
// the credential events (password change, global suspend).
type SecurityStampRotatedEvent struct {
	PersonID ID
	Reason   string
	At       time.Time
}

func (SecurityStampRotatedEvent) isPersonEvent() {}
