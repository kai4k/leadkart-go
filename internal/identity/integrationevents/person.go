package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// PersonCreatedV1 — a new global Person identity has been added (first
// time this email enters the system). Consumed by Notifications
// (welcome email) + future modules.
//
// Platform-scoped: Person is global identity; no per-tenant context
// per `multi-tenancy.md` "Identity model".
type PersonCreatedV1 struct {
	platformMarker

	PersonID      uuid.UUID `json:"person_id"`
	Email         string    `json:"email"`
	FirstName     string    `json:"first_name"`
	LastName      string    `json:"last_name"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (PersonCreatedV1) Topic() string { return "identity.person_created.v1" }

// OccurredAt returns the domain timestamp.
func (e PersonCreatedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// PersonPasswordChangedV1 — Person rotated their password. The
// SecurityStamp on the Person changed; Identity subscribers MUST
// revoke every refresh-token family for this Person across tenants
// (logout-all-sessions choreography per `security.md` "SecurityStamp
// rotation triggers").
type PersonPasswordChangedV1 struct {
	platformMarker

	PersonID      uuid.UUID `json:"person_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (PersonPasswordChangedV1) Topic() string { return "identity.person_password_changed.v1" }

// OccurredAt returns the domain timestamp.
func (e PersonPasswordChangedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// PersonProfileUpdatedV1 — Person changed their display name
// (FirstName + LastName). Platform-scoped per the .NET parent's
// vocabulary split (Person fields global; Membership profile fields
// tenant-scoped — see MembershipProfileUpdatedV1 for the tenant-scoped
// counterpart). Consumed by Notifications (display-name update) +
// audit.
type PersonProfileUpdatedV1 struct {
	platformMarker

	PersonID      uuid.UUID `json:"person_id"`
	OldFirstName  string    `json:"old_first_name"`
	OldLastName   string    `json:"old_last_name"`
	NewFirstName  string    `json:"new_first_name"`
	NewLastName   string    `json:"new_last_name"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (PersonProfileUpdatedV1) Topic() string { return "identity.person_profile_updated.v1" }

// OccurredAt returns the domain timestamp.
func (e PersonProfileUpdatedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// PersonGloballySuspendedV1 — Person was globally banned (compliance,
// fraud, cross-tenant abuse). Distinct from
// Membership.Left and Membership.SwitchedOff (per-tenant).
//
// Auth subscribers MUST kill every refresh-token family for this
// PersonID across tenants AND block login attempts. Notifications +
// SIEM subscribers may surface alerts.
type PersonGloballySuspendedV1 struct {
	platformMarker

	PersonID      uuid.UUID `json:"person_id"`
	Reason        string    `json:"reason"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (PersonGloballySuspendedV1) Topic() string { return "identity.person_globally_suspended.v1" }

// OccurredAt returns the domain timestamp.
func (e PersonGloballySuspendedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// PersonGlobalSuspensionLiftedV1 — global suspension reversed by
// operator. Subscribers re-enable login + remove SIEM block.
type PersonGlobalSuspensionLiftedV1 struct {
	platformMarker

	PersonID      uuid.UUID `json:"person_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (PersonGlobalSuspensionLiftedV1) Topic() string {
	return "identity.person_global_suspension_lifted.v1"
}

// OccurredAt returns the domain timestamp.
func (e PersonGlobalSuspensionLiftedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// PersonEmailChangedV1 — the Person's sign-in email was replaced (ADR 0078: an
// admin's direct edit, or an approved email-change request). Email is the global
// identity primary; changing it ends every session per `security.md`
// SecurityStamp rotation triggers: the command revokes every refresh-token family
// in the same transaction and the stamp-cache subscriber evicts the stamp.
//
// ChangedBy is the person who applied the change; RequestID the approved request
// (empty for a direct edit). NotifyTenantID and NotifyMembershipID name the inbox
// the Notifications module tells "your sign-in email was changed" (empty: nobody).
type PersonEmailChangedV1 struct {
	platformMarker

	PersonID           uuid.UUID `json:"person_id"`
	OldEmail           string    `json:"old_email"`
	NewEmail           string    `json:"new_email"`
	ChangedBy          uuid.UUID `json:"changed_by"`
	RequestID          string    `json:"request_id,omitempty"`
	NotifyTenantID     string    `json:"notify_tenant_id,omitempty"`
	NotifyMembershipID string    `json:"notify_membership_id,omitempty"`
	OccurredAtUTC      time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (PersonEmailChangedV1) Topic() string { return "identity.person_email_changed.v1" }

// OccurredAt returns the domain timestamp.
func (e PersonEmailChangedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// PersonPasswordResetByAdminV1 — an admin (or LeadKart staff) replaced the
// Person's password with a temporary one (ADR 0078). The audit signal: who reset
// whose password, never the value. [PersonPasswordChangedV1] fires beside it as
// the security signal; the command revoked every refresh-token family in the same
// transaction.
type PersonPasswordResetByAdminV1 struct {
	platformMarker

	PersonID      uuid.UUID `json:"person_id"`
	ResetBy       uuid.UUID `json:"reset_by"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (PersonPasswordResetByAdminV1) Topic() string {
	return "identity.person_password_reset_by_admin.v1"
}

// OccurredAt returns the domain timestamp.
func (e PersonPasswordResetByAdminV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// PersonInitialPasswordIssuedV1 — a person who was active in no company joined one (a new
// member, or the owner of a newly registered company), and that company's initial password
// replaced their credential (ADR 0078, re-review RR-C1): a must-change temporary password with
// a lifetime. The audit signal: whose, by which company and membership, who typed it (empty
// when no person was behind the call), never the value. [PersonPasswordChangedV1] fires beside
// it; the command revoked every refresh-token family in the same transaction.
type PersonInitialPasswordIssuedV1 struct {
	platformMarker

	PersonID      uuid.UUID `json:"person_id"`
	TenantID      string    `json:"tenant_id"`
	MembershipID  string    `json:"membership_id"`
	IssuedBy      string    `json:"issued_by,omitempty"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (PersonInitialPasswordIssuedV1) Topic() string {
	return "identity.person_initial_password_issued.v1"
}

// OccurredAt returns the domain timestamp.
func (e PersonInitialPasswordIssuedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// PersonAccountLockedV1 — Person hit the [person.MaxFailedLogins]
// threshold; account is now locked until LockedUntilUTC. Platform-
// scoped (account is global; lockout doesn't carry a tenant).
//
// Per NIST 800-63B §5.2.2 + OWASP Authentication Cheat Sheet 2025
// §7.4 brute-force defense — SIEM subscribers correlate with the
// calling IP / device label to spot enumeration sweeps. Notifications
// MAY send "your account was locked" email (Auth0 / Okta default; the
// .NET parent enables this by default).
type PersonAccountLockedV1 struct {
	platformMarker

	PersonID       uuid.UUID `json:"person_id"`
	LockedUntilUTC time.Time `json:"locked_until_utc"`
	FailedCount    int       `json:"failed_count"`
	OccurredAtUTC  time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (PersonAccountLockedV1) Topic() string { return "identity.person_account_locked.v1" }

// OccurredAt returns the domain timestamp.
func (e PersonAccountLockedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// PersonAccountUnlockedV1 — Person logged in successfully after one
// or more failed attempts (or after a prior lockout). Closes out the
// SIEM correlation window opened by [PersonAccountLockedV1].
// Platform-scoped (account is global).
type PersonAccountUnlockedV1 struct {
	platformMarker

	PersonID      uuid.UUID `json:"person_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (PersonAccountUnlockedV1) Topic() string { return "identity.person_account_unlocked.v1" }

// OccurredAt returns the domain timestamp.
func (e PersonAccountUnlockedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// Compile-time assertions + registration.
var (
	_ Platform = PersonCreatedV1{}
	_ Platform = PersonPasswordChangedV1{}
	_ Platform = PersonProfileUpdatedV1{}
	_ Platform = PersonGloballySuspendedV1{}
	_ Platform = PersonGlobalSuspensionLiftedV1{}
	_ Platform = PersonPasswordResetByAdminV1{}
	_ Platform = PersonInitialPasswordIssuedV1{}
	_ Platform = PersonEmailChangedV1{}
	_ Platform = PersonAccountLockedV1{}
	_ Platform = PersonAccountUnlockedV1{}

	_ = register(PersonCreatedV1{})
	_ = register(PersonPasswordChangedV1{})
	_ = register(PersonProfileUpdatedV1{})
	_ = register(PersonGloballySuspendedV1{})
	_ = register(PersonGlobalSuspensionLiftedV1{})
	_ = register(PersonPasswordResetByAdminV1{})
	_ = register(PersonInitialPasswordIssuedV1{})
	_ = register(PersonEmailChangedV1{})
	_ = register(PersonAccountLockedV1{})
	_ = register(PersonAccountUnlockedV1{})
)

// PersonSecurityStampRotatedV1 — the Person's SecurityStamp was rotated because
// an authority fact of one of their memberships changed (role assigned or
// revoked, permission overrides replaced, membership deactivated or
// reactivated). Access tokens minted before now answer 401 stale_token; the
// session is NOT ended — subscribers evict the cached stamp and MUST NOT
// revoke refresh-token families (the BFF's silent refresh re-mints the token
// from the current roles).
type PersonSecurityStampRotatedV1 struct {
	platformMarker

	PersonID      uuid.UUID `json:"person_id"`
	Reason        string    `json:"reason"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (PersonSecurityStampRotatedV1) Topic() string {
	return "identity.person_security_stamp_rotated.v1"
}

// OccurredAt returns the domain timestamp.
func (e PersonSecurityStampRotatedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

var (
	_ Platform = PersonSecurityStampRotatedV1{}
	_          = register(PersonSecurityStampRotatedV1{})
)

// PersonSessionStartedV1 — the person signed in and SessionID (the refresh-token
// family the sign-in opened) is now their one session: one device at a time (owner
// decision 2026-11-29). PreviousSessionID is the session it replaced (the zero UUID for
// the first sign-in); its access tokens answer 401 session_replaced from now on, and
// its refresh family was revoked in the same transaction (reason session_replaced, its
// own RefreshTokenFamilyRevokedV1). SessionTenantID and SessionMembershipID name the company
// the session opened in (owner decision 4, 2026-12-08). Subscribers evict the cached session
// guard (the backstop of the repository's own eviction after the commit), and Notifications
// tells every other company where the person is still current that they signed in elsewhere.
// The event stays Platform: it is the person's, and the companies it concerns are several.
type PersonSessionStartedV1 struct {
	platformMarker

	PersonID            uuid.UUID `json:"person_id"`
	SessionID           uuid.UUID `json:"session_id"`
	PreviousSessionID   uuid.UUID `json:"previous_session_id"`
	SessionTenantID     uuid.UUID `json:"tenant_id"`
	SessionMembershipID uuid.UUID `json:"membership_id"`
	OccurredAtUTC       time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (PersonSessionStartedV1) Topic() string { return "identity.person_session_started.v1" }

// OccurredAt returns the domain timestamp.
func (e PersonSessionStartedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

var (
	_ Platform = PersonSessionStartedV1{}
	_          = register(PersonSessionStartedV1{})
)

// PersonSessionEndedV1 — the person signed out of SessionID, their current session
// (sign-out, revoking that device, signing out everywhere), and has no session until
// the next sign-in. Its access tokens are refused from now on; its refresh family was
// revoked in the same transaction (its own RefreshTokenFamilyRevokedV1). Subscribers
// evict the cached session guard (the backstop of the repository's own eviction after
// the commit).
type PersonSessionEndedV1 struct {
	platformMarker

	PersonID      uuid.UUID `json:"person_id"`
	SessionID     uuid.UUID `json:"session_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (PersonSessionEndedV1) Topic() string { return "identity.person_session_ended.v1" }

// OccurredAt returns the domain timestamp.
func (e PersonSessionEndedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

var (
	_ Platform = PersonSessionEndedV1{}
	_          = register(PersonSessionEndedV1{})
)
