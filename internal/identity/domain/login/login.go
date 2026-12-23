// Package login defines the Login aggregate: the sign-in of ONE membership, a company and an
// email (ADR 0079 amendment, 2026-12-09; owner: "Email + Company matters").
//
// A person (one row per email) may belong to several companies; each membership has its own
// login: its own password (an Argon2id hash), its own forced change and temporary-password
// lifetime, and its own security stamp, which every access token minted for that membership
// carries, and its own failed-attempt counter and lock (fix round 1, C1 + I4). A company's admin
// therefore changes only their company's login, and a credential change, a reset, a stamp
// rotation or a lock in one company never touches another's. The person keeps one current
// session per company (one device per login, fix round 1, I1).
//
// A membership with no login row has no password and no stamp: it cannot sign in, and nothing
// it could revoke exists. The repository writes the row with the first credential or stamp
// rotation ([Repository.UpdateByID] starts from [New] when there is none).
package login

import (
	"fmt"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// ErrInvalid is the sentinel for login invariant violations.
var ErrInvalid = errs.New(errs.KindInvalidInput, "login", "invalid login")

// Owner names whose login it is: the membership (the key), and the person and company it
// belongs to now. A membership moved to another person (an email change, ADR 0079 amendment
// goal 5) has a new owner; the repository refuses a write aimed at an owner the membership no
// longer has.
type Owner struct {
	MembershipID memberid.ID
	PersonID     person.ID
	TenantID     tenancy.ID
}

// OwnerOf is the owner of membership m as it is now.
func OwnerOf(m *membership.Membership) Owner {
	return Owner{MembershipID: m.ID(), PersonID: m.PersonID(), TenantID: m.TenantID()}
}

// Login is the aggregate root, keyed by its membership.
type Login struct {
	membershipID       memberid.ID
	personID           person.ID
	tenantID           tenancy.ID
	passwordHash       person.PasswordHash
	securityStamp      person.SecurityStamp
	mustChangePassword bool
	// temporaryPasswordExpiresAt is the end of an admin-issued temporary password (ADR 0078);
	// zero for the member's own password.
	temporaryPasswordExpiresAt time.Time
	// passwordSetAt is when the password was last written (zero: none, or unknown); see
	// [PasswordSettled].
	passwordSetAt time.Time
	// The failed-attempt counter and lock of this login (lockout.go).
	count Counter
	// deviceReset is set by an admin-issued password: the known browsers' counts of this login are
	// cleared with its own ([Login.PullDeviceReset]).
	deviceReset bool
	events      []Event
}

// New is the login of a membership that has none yet: no password, the caller's fresh security stamp, no
// event (nothing happened until a credential is issued or the stamp rotates).
func New(owner Owner, stamp person.SecurityStamp) (*Login, error) {
	switch {
	case owner.MembershipID.IsZero():
		return nil, fmt.Errorf("%w: membership id required", ErrInvalid)
	case owner.PersonID.IsZero():
		return nil, fmt.Errorf("%w: person id required", ErrInvalid)
	case owner.TenantID.IsZero():
		return nil, fmt.Errorf("%w: tenant id required", ErrInvalid)
	}
	return &Login{
		membershipID:  owner.MembershipID,
		personID:      owner.PersonID,
		tenantID:      owner.TenantID,
		securityStamp: stamp,
	}, nil
}

// Snapshot is the persistence DTO consumed by [UnmarshalFromDB].
type Snapshot struct {
	Owner                      Owner
	PasswordHash               person.PasswordHash
	SecurityStamp              person.SecurityStamp
	MustChangePassword         bool
	TemporaryPasswordExpiresAt time.Time
	PasswordSetAt              time.Time
	FailedLoginCount           int
	LockedUntil                time.Time
	LastFailedLoginAt          time.Time
}

// UnmarshalFromDB re-hydrates a Login from persistence. Repository-only; does not re-validate.
func UnmarshalFromDB(s Snapshot) *Login {
	return &Login{
		membershipID:               s.Owner.MembershipID,
		personID:                   s.Owner.PersonID,
		tenantID:                   s.Owner.TenantID,
		passwordHash:               s.PasswordHash,
		securityStamp:              s.SecurityStamp,
		mustChangePassword:         s.MustChangePassword,
		temporaryPasswordExpiresAt: s.TemporaryPasswordExpiresAt,
		passwordSetAt:              s.PasswordSetAt,
		count:                      NewCounter(person.LockoutState{FailedCount: s.FailedLoginCount, LastFailedAt: s.LastFailedLoginAt, LockedUntil: s.LockedUntil}),
	}
}

// ----- Getters --------------------------------------------------------------

// MembershipID is the membership this login belongs to (the key).
func (l *Login) MembershipID() memberid.ID { return l.membershipID }

// PersonID is the person whose membership it is now.
func (l *Login) PersonID() person.ID { return l.personID }

// TenantID is the company of the membership.
func (l *Login) TenantID() tenancy.ID { return l.tenantID }

// Owner is whose login it is.
func (l *Login) Owner() Owner {
	return Owner{MembershipID: l.membershipID, PersonID: l.personID, TenantID: l.tenantID}
}

// PasswordHash is the Argon2id PHC string; the zero hash when there is no password. Never log it.
func (l *Login) PasswordHash() person.PasswordHash { return l.passwordHash }

// PasswordSetAt is when the password was last written; zero when there is none (or unknown).
func (l *Login) PasswordSetAt() time.Time { return l.passwordSetAt }

// HasCredential reports whether the membership has a password at all (an imported member has
// none until activation issues a temporary one).
func (l *Login) HasCredential() bool { return !l.passwordHash.IsZero() }

// SecurityStamp is the stamp every access token of this membership carries.
func (l *Login) SecurityStamp() person.SecurityStamp { return l.securityStamp }

// MustChangePassword reports whether the password was issued by an admin (BRD line 241): the
// member must replace it at the next sign-in.
func (l *Login) MustChangePassword() bool { return l.mustChangePassword }

// TemporaryPasswordExpiresAt is when the admin-issued temporary password stops signing in; zero
// when the password is the member's own (ADR 0078, review ACR-C2).
func (l *Login) TemporaryPasswordExpiresAt() time.Time { return l.temporaryPasswordExpiresAt }

// TemporaryPasswordExpired reports whether the password is an admin-issued temporary one whose
// lifetime is over at now: sign-in refuses it.
func (l *Login) TemporaryPasswordExpired(now time.Time) bool {
	return !l.temporaryPasswordExpiresAt.IsZero() && !now.Before(l.temporaryPasswordExpiresAt)
}

// ----- State transitions ----------------------------------------------------

// ChangePassword is the member's own change (Account and Security, or the forced change after a
// temporary password): the new hash is stored, the forced change and the temporary lifetime end,
// and the stamp rotates (every access token of this membership dies on its next request).
// Records [PasswordChangedEvent]. NOT idempotent.
func (l *Login) ChangePassword(newHash person.PasswordHash, stamp person.SecurityStamp, now time.Time) error {
	if newHash.IsZero() {
		return fmt.Errorf("%w: new password hash required", ErrInvalid)
	}
	now = now.UTC()
	l.passwordHash = newHash
	l.passwordSetAt = now
	l.securityStamp = stamp
	l.mustChangePassword = false
	l.temporaryPasswordExpiresAt = time.Time{}
	l.recordEvent(PasswordChangedEvent{Owner: l.Owner(), At: now})
	return nil
}

// ResetPasswordByAdmin replaces the password with a temporary one an administrator of this
// company (or LeadKart staff) handed out (ADR 0078): stored as its hash, the stamp rotates, the
// member must change it at the next sign-in, and it lives until expiresAt. by is the person who
// reset it, never the member themself. Records [PasswordResetByAdminEvent] (the audit) and
// [PasswordChangedEvent] (the security signal). NOT idempotent.
func (l *Login) ResetPasswordByAdmin(newHash person.PasswordHash, stamp person.SecurityStamp, by person.ID, expiresAt, now time.Time) error {
	switch {
	case newHash.IsZero():
		return fmt.Errorf("%w: new password hash required", ErrInvalid)
	case by.IsZero():
		return fmt.Errorf("%w: the resetting person is required for audit", ErrInvalid)
	case by == l.personID:
		return fmt.Errorf("%w: a person cannot reset their own password; they change it", ErrInvalid)
	case !expiresAt.After(now):
		return fmt.Errorf("%w: a temporary password needs a lifetime", ErrInvalid)
	}
	now = now.UTC()
	l.setTemporary(newHash, stamp, expiresAt, now)
	l.recordEvent(PasswordResetByAdminEvent{Owner: l.Owner(), By: by, At: now})
	l.recordEvent(PasswordChangedEvent{Owner: l.Owner(), At: now})
	return nil
}

// IssueInitialPassword gives the membership its first password, or a fresh one as it comes back:
// the password an admin typed when adding the member, the owner's at registration, or the
// temporary password of an activation or reactivation (ADR 0078 RR-C1; ADR 0079 amendment goal
// 7: every activation issues this company's own). The member must change it at the next
// sign-in, and it lives until expiresAt; the stamp rotates. by is the acting person (empty when
// no person is behind the call, an onboarding run). Records [InitialPasswordIssuedEvent] (the
// audit, never the value) and [PasswordChangedEvent]. NOT idempotent.
func (l *Login) IssueInitialPassword(newHash person.PasswordHash, stamp person.SecurityStamp, by person.ID, expiresAt, now time.Time) error {
	switch {
	case newHash.IsZero():
		return fmt.Errorf("%w: new password hash required", ErrInvalid)
	case !by.IsZero() && by == l.personID:
		return fmt.Errorf("%w: a person cannot issue their own initial password", ErrInvalid)
	case !expiresAt.After(now):
		return fmt.Errorf("%w: an initial password needs a lifetime", ErrInvalid)
	}
	now = now.UTC()
	l.setTemporary(newHash, stamp, expiresAt, now)
	l.recordEvent(InitialPasswordIssuedEvent{Owner: l.Owner(), By: by, At: now})
	l.recordEvent(PasswordChangedEvent{Owner: l.Owner(), At: now})
	return nil
}

// setTemporary stores an admin-issued password: the hash, a new stamp, the forced change and
// the lifetime. It clears this login's failed-attempt counter and lock (the company's admin reset
// of this login, fix round 1 C1 + I4; never another login's), recording [AccountUnlockedEvent]
// when there was something to clear.
func (l *Login) setTemporary(hash person.PasswordHash, stamp person.SecurityStamp, expiresAt, now time.Time) {
	l.passwordHash = hash
	l.passwordSetAt = now.UTC()
	l.securityStamp = stamp
	l.mustChangePassword = true
	l.temporaryPasswordExpiresAt = expiresAt.UTC()
	l.deviceReset = true
	if l.clearLockout() {
		l.recordEvent(AccountUnlockedEvent{Owner: l.Owner(), At: now})
	}
}

// RotateSecurityStamp ends every access token of this membership on its next request because an
// authority fact of the membership changed (a role, the permission overrides, the status) or the
// email it signs in with did: the BFF's silent refresh re-mints the token, or, when the session
// was revoked too, the member signs in again. reason is the stable audit label. Records
// [SecurityStampRotatedEvent]. NOT idempotent.
func (l *Login) RotateSecurityStamp(reason string, stamp person.SecurityStamp, now time.Time) error {
	if strings.TrimSpace(reason) == "" {
		return fmt.Errorf("%w: stamp rotation reason required for audit", ErrInvalid)
	}
	l.securityStamp = stamp
	l.recordEvent(SecurityStampRotatedEvent{Owner: l.Owner(), Reason: reason, At: now.UTC()})
	return nil
}

// ExpireTemporaryPassword ends a still-valid temporary password at now (the member was switched
// off or left the company that issued it): whoever was told it can no longer sign in with it.
// Reports whether there was one to end; the caller persists only then.
func (l *Login) ExpireTemporaryPassword(now time.Time) bool {
	if l.temporaryPasswordExpiresAt.IsZero() || l.TemporaryPasswordExpired(now) {
		return false
	}
	l.temporaryPasswordExpiresAt = now.UTC()
	return true
}

// ----- Event handling -------------------------------------------------------

// PullEvents drains recorded events.
func (l *Login) PullEvents() []Event {
	if len(l.events) == 0 {
		return nil
	}
	out := l.events
	l.events = nil
	return out
}

func (l *Login) recordEvent(e Event) {
	l.events = append(l.events, e)
}
