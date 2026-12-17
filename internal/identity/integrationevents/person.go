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

// PersonPasswordChangedV1 — the password of the person's login in one company changed (their
// own change, an admin's reset, an initial or temporary password; ADR 0079 amendment
// 2026-12-09: a login is a membership's). TenantID and MembershipID name that login. Identity
// subscribers evict the person's cached session guard and revoke the person's refresh-token
// families in THAT company only; another company's sessions stay.
type PersonPasswordChangedV1 struct {
	platformMarker

	PersonID      uuid.UUID `json:"person_id"`
	TenantID      uuid.UUID `json:"tenant_id"`
	MembershipID  string    `json:"membership_id"`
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

// PersonEmailChangedV1 — a sign-in email was replaced (ADR 0078). Two shapes:
//   - a company's change (an admin's edit, or an approved email-change request; ADR 0079
//     amendment, goal 5): only that company's membership moved from PersonID to MovedToPersonID,
//     the person holding the new address; TenantID names the company, and only its sessions end;
//   - LeadKart staff re-addressed PersonID in every company (MovedToPersonID nil, TenantID
//     empty): every session of the person ends.
//
// The command revokes the refresh-token families in the same transaction and the stamp-cache
// subscriber evicts the cached guard of each person named. ChangedBy is the person who applied
// the change; RequestID the approved request (empty for a direct edit). NotifyTenantID and
// NotifyMembershipID name the inbox the Notifications module tells "your sign-in email was
// changed" (empty: nobody).
type PersonEmailChangedV1 struct {
	platformMarker

	PersonID           uuid.UUID `json:"person_id"`
	MovedToPersonID    uuid.UUID `json:"moved_to_person_id,omitzero"`
	TenantID           uuid.UUID `json:"tenant_id,omitzero"`
	OldEmail           string    `json:"old_email"`
	NewEmail           string    `json:"new_email"`
	ChangedBy          uuid.UUID `json:"changed_by"`
	RequestID          string    `json:"request_id,omitempty"`
	NotifyTenantID     string    `json:"notify_tenant_id,omitempty"`
	NotifyMembershipID string    `json:"notify_membership_id,omitempty"`
	// MembershipID is the membership a company's change re-addressed (absent on a staff change, which re-addresses
	// the person in every company). ChangedByAnother: someone other than the member made the change (an admin,
	// an approver, LeadKart staff), so the new address may give the member the imported customers waiting on it
	// (lane OW round 1); a member's own change moves nothing.
	MembershipID     uuid.UUID `json:"membership_id,omitzero"`
	ChangedByAnother bool      `json:"changed_by_another,omitzero"`
	OccurredAtUTC    time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (PersonEmailChangedV1) Topic() string { return "identity.person_email_changed.v1" }

// OccurredAt returns the domain timestamp.
func (e PersonEmailChangedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// PersonPasswordResetByAdminV1 — an admin of the company (or LeadKart staff) replaced the
// password of the person's login in that company (TenantID, MembershipID) with a temporary one
// (ADR 0078). The audit signal: who reset whose password, never the value.
// [PersonPasswordChangedV1] fires beside it as the security signal; the command revoked that
// company's refresh-token families in the same transaction.
type PersonPasswordResetByAdminV1 struct {
	platformMarker

	PersonID      uuid.UUID `json:"person_id"`
	TenantID      uuid.UUID `json:"tenant_id"`
	MembershipID  string    `json:"membership_id"`
	ResetBy       uuid.UUID `json:"reset_by"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (PersonPasswordResetByAdminV1) Topic() string {
	return "identity.person_password_reset_by_admin.v1"
}

// OccurredAt returns the domain timestamp.
func (e PersonPasswordResetByAdminV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// PersonInitialPasswordIssuedV1 — a membership was given its password (adding a member,
// registering a company, an activation or a reactivation; ADR 0078 RR-C1, ADR 0079 amendment
// goal 7): a must-change temporary password with a lifetime, for that company's login only. The
// audit signal: whose, by which company and membership, who issued it (empty when no person was
// behind the call), never the value. [PersonPasswordChangedV1] fires beside it.
type PersonInitialPasswordIssuedV1 struct {
	platformMarker

	PersonID      uuid.UUID `json:"person_id"`
	TenantID      uuid.UUID `json:"tenant_id"`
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

// PersonAccountLockedV1 — the person's login in one company (TenantID, MembershipID) hit the
// [person.MaxFailedLogins] threshold and is locked until LockedUntilUTC (per login since the ADR
// 0079 amendment fix round 1, C1; the person's other logins are not locked). Platform-scoped like
// the person's other events. It announces the login's own lock, the one that holds for browsers that have
// not signed in (ADR 0079 amendment, the known browser); a known browser's own lock is never announced.
//
// Per NIST 800-63B §5.2.2 + OWASP Authentication Cheat Sheet 2025
// §7.4 brute-force defense — SIEM subscribers correlate with the
// calling IP / device label to spot enumeration sweeps. Notifications
// MAY send "your account was locked" email (Auth0 / Okta default; the
// .NET parent enables this by default).
type PersonAccountLockedV1 struct {
	platformMarker

	PersonID       uuid.UUID `json:"person_id"`
	TenantID       uuid.UUID `json:"tenant_id"`
	MembershipID   string    `json:"membership_id"`
	LockedUntilUTC time.Time `json:"locked_until_utc"`
	FailedCount    int       `json:"failed_count"`
	OccurredAtUTC  time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (PersonAccountLockedV1) Topic() string { return "identity.person_account_locked.v1" }

// OccurredAt returns the domain timestamp.
func (e PersonAccountLockedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// PersonAccountUnlockedV1 — the person's login in one company was cleared after one or more
// failed attempts (or a lock): its own successful sign-in, or an admin-issued password. Closes
// out the SIEM correlation window opened by [PersonAccountLockedV1].
type PersonAccountUnlockedV1 struct {
	platformMarker

	PersonID      uuid.UUID `json:"person_id"`
	TenantID      uuid.UUID `json:"tenant_id"`
	MembershipID  string    `json:"membership_id"`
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

// PersonSecurityStampRotatedV1 — the stamp of the person's login in one company (TenantID,
// MembershipID) was rotated because an authority fact of that membership changed (role assigned
// or revoked, permission overrides replaced, switched off, activated, left, reactivated). Access
// tokens of that membership minted before now answer 401 stale_token; another company's tokens
// are untouched (ADR 0079 amendment, goal 8). The session is NOT ended — subscribers evict the
// cached guard and MUST NOT revoke refresh-token families (the BFF's silent refresh re-mints the
// token from the current roles).
type PersonSecurityStampRotatedV1 struct {
	platformMarker

	PersonID      uuid.UUID `json:"person_id"`
	TenantID      uuid.UUID `json:"tenant_id"`
	MembershipID  string    `json:"membership_id"`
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
