// Package person defines the Person aggregate — global identity in
// LeadKart's Auth0/Entra-ID-style identity model (per LeadKart .NET
// `multi-tenancy.md` "Identity model" doctrine).
//
// Person is NOT tenant-scoped. One Person can hold many TenantMemberships
// across tenants over time, but at any moment only ONE Membership is
// Active (DB-enforced via partial unique index per `database.md`).
//
// Aggregate composition:
//   - [ID]: UUIDv7 primary key.
//   - [email.Address]: globally unique system-wide.
//   - First/last name: profile data; stored on Person not Membership.
//   - [PasswordHash] + [SecurityStamp]: credential VOs (defined in
//     credential.go in this package).
//   - IsActive: rare global suspension (compliance/fraud/operator action).
//
// Per-tenant context (Status, RoleAssignments, Designation, ReportsTo,
// JoinedAt) lives on [TenantMembership] in the sibling package.
package person

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/common/humantext"
)

// ID is the Person primary key. UUIDv7 string for B-tree locality.
type ID string

// IsZero reports whether the ID is unset.
func (i ID) IsZero() bool { return i == "" }

// String returns the underlying UUID string.
func (i ID) String() string { return string(i) }

// nameMaxLen caps first/last name fields. UI + audit pressure choose 100
// (Indian names with patronyms can run long; 100 chars is generous).
const nameMaxLen = 100

// Account-lockout thresholds per NIST 800-63B §5.2.2 + OWASP
// Authentication Cheat Sheet 2025 §7.4. Per-account counter (NOT
// per-IP — IP rate-limit is a separate concern at the HTTP edge).
//
//   - MaxFailedLogins: how many consecutive failed attempts in the
//     sliding window trigger a lockout.
//   - LockoutWindow:   how far back we look when deciding "consecutive"
//     — last_failed_login_at older than this resets the counter.
//   - LockoutDuration: how long [Person.LockedUntil] is set into the
//     future once the threshold is crossed.
//
// 10/15min/15min are Auth0 + Okta defaults; the values are deliberately
// exported so an operator-tunable PasswordPolicy override can read them
// as upper bounds in a future iteration.
const (
	MaxFailedLogins = 10
	LockoutWindow   = 15 * time.Minute
	LockoutDuration = 15 * time.Minute
)

// Person is the aggregate root.
type Person struct {
	id                     ID
	email                  email.Address
	firstName              string
	lastName               string
	passwordHash           PasswordHash
	securityStamp          SecurityStamp
	isActive               bool
	isGloballySuspended    bool      // rare global ban — compliance / fraud / cross-tenant abuse
	globalSuspensionReason string    // populated when isGloballySuspended; cleared on Lift
	globallySuspendedAt    time.Time // zero unless suspended; reset on Lift
	mustChangePassword     bool      // BRD line 241 — true when admin/operator provisioned the credential
	failedLoginCount       int       // NIST 800-63B §5.2.2 sliding-window counter
	lockedUntil            time.Time // zero unless locked + LockedUntil > now
	lastFailedLoginAt      time.Time // drives the sliding-window reset
	currentSession         SessionID // the one signed-in device (zero: never signed in)
	createdAt              time.Time
	// temporaryPasswordExpiresAt is the end of an admin-issued temporary password (ADR 0078);
	// zero for the person's own password.
	temporaryPasswordExpiresAt time.Time
	events                     []Event
}

// New constructs a brand-new Person. Returns [ErrInvalid] (wrapped) on
// invariant violation. The aggregate emits [CreatedEvent] which the
// repository drains via [PullEvents] when persisting.
//
// `now` is the explicit instant for createdAt + event timestamp per the
// clock-injection refactor.
func New(id ID, e email.Address, firstName, lastName string, passwordHash PasswordHash, now time.Time) (*Person, error) {
	p, err := newPerson(id, e, firstName, lastName, now)
	if err != nil {
		return nil, err
	}
	if passwordHash.IsZero() {
		return nil, fmt.Errorf("%w: password hash required", ErrInvalid)
	}
	p.passwordHash = passwordHash
	p.recordEvent(CreatedEvent{
		PersonID:  id,
		Email:     e,
		FirstName: p.firstName,
		LastName:  p.lastName,
		At:        p.createdAt,
	})
	return p, nil
}

// NewAwaitingActivation constructs a Person added by a bulk import (plan 2026-12-07): the
// same id, email and name rules as [New], but no credential. The person cannot sign in
// ([Person.MaySignIn] is false) until activation issues a temporary password (ADR 0079,
// pre-flight F7: everyone not Active in another company gets one). The person is active
// (isActive true, exactly as [New]) so an imported member who is not yet activated is an
// eligible reporting manager (pre-flight F16). No domain event: the import records one
// integration event per chunk, never one per person.
func NewAwaitingActivation(id ID, e email.Address, firstName, lastName string, now time.Time) (*Person, error) {
	return newPerson(id, e, firstName, lastName, now)
}

// CheckName is the rule a new person's first or last name meets, decided on the TRIMMED value:
// not blank, at most 100 characters, no refused character. The error is a *humantext.Error
// naming field (required, too_long or a refused character), so a caller that judges many names
// before constructing anyone (a bulk import's rows) reports each field with the constructors'
// own rule.
func CheckName(field, name string) error {
	switch {
	case name == "":
		return humantext.Required(field)
	case utf8.RuneCountInString(name) > nameMaxLen:
		return humantext.TooLong(field)
	}
	return humantext.Check(field, name)
}

// newPerson is the one body of the constructors: the id, email and name invariants, a fresh
// security stamp, active, no credential and no event.
func newPerson(id ID, e email.Address, firstName, lastName string, now time.Time) (*Person, error) {
	if id.IsZero() {
		return nil, fmt.Errorf("%w: id required", ErrInvalid)
	}
	if e.IsZero() {
		return nil, fmt.Errorf("%w: email required", ErrInvalid)
	}
	// Names are trimmed first, so the limit is measured on what is stored.
	firstName, lastName = strings.TrimSpace(firstName), strings.TrimSpace(lastName)
	if err := CheckName("first_name", firstName); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := CheckName("last_name", lastName); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return &Person{
		id:            id,
		email:         e,
		firstName:     firstName,
		lastName:      lastName,
		securityStamp: NewSecurityStamp(),
		isActive:      true,
		createdAt:     now.UTC(),
	}, nil
}

// NewWithMustChangePassword constructs a Person whose credential was
// provisioned by an admin/operator — per BRD line 241 the new Person
// MUST be forced through the change-password flow on first login.
//
// Used by RegisterTenant (the admin Person created during tenant
// onboarding) and CreateUser (a user Person whose initial password
// was chosen by the inviting admin). ChangePassword clears the flag;
// ResetPasswordByAdmin sets it again.
//
// The initial password lives until expiresAt, like every password an admin issues (ADR
// 0078, re-review 2 RR2-M6: one rule whether or not the person existed); one without a
// lifetime is refused with [ErrInvalid].
//
// Wraps [New] so all invariant validation flows through one path —
// the only difference is the trailing flag and the lifetime.
func NewWithMustChangePassword(id ID, e email.Address, firstName, lastName string, passwordHash PasswordHash, expiresAt, now time.Time) (*Person, error) {
	if !expiresAt.After(now) {
		return nil, fmt.Errorf("%w: an initial password needs a lifetime", ErrInvalid)
	}
	p, err := New(id, e, firstName, lastName, passwordHash, now)
	if err != nil {
		return nil, err
	}
	p.mustChangePassword = true
	p.temporaryPasswordExpiresAt = expiresAt.UTC()
	return p, nil
}

// Snapshot is the persistence-layer DTO consumed by [UnmarshalFromDB].
type Snapshot struct {
	ID                     ID
	Email                  email.Address
	FirstName              string
	LastName               string
	PasswordHash           PasswordHash
	SecurityStamp          SecurityStamp
	IsActive               bool
	IsGloballySuspended    bool
	GlobalSuspensionReason string
	GloballySuspendedAt    time.Time
	MustChangePassword     bool
	FailedLoginCount       int
	LockedUntil            time.Time
	LastFailedLoginAt      time.Time
	CurrentSession         SessionID
	CreatedAt              time.Time
	// TemporaryPasswordExpiresAt: zero when the password is the person's own.
	TemporaryPasswordExpiresAt time.Time
}

// UnmarshalFromDB re-hydrates a Person from persistence. Used ONLY by
// the repository on read paths — does NOT re-validate (TDL canon).
func UnmarshalFromDB(s Snapshot) *Person {
	return &Person{
		id:                     s.ID,
		email:                  s.Email,
		firstName:              s.FirstName,
		lastName:               s.LastName,
		passwordHash:           s.PasswordHash,
		securityStamp:          s.SecurityStamp,
		isActive:               s.IsActive,
		isGloballySuspended:    s.IsGloballySuspended,
		globalSuspensionReason: s.GlobalSuspensionReason,
		globallySuspendedAt:    s.GloballySuspendedAt,
		mustChangePassword:     s.MustChangePassword,
		failedLoginCount:       s.FailedLoginCount,
		lockedUntil:            s.LockedUntil,
		lastFailedLoginAt:      s.LastFailedLoginAt,
		currentSession:         s.CurrentSession,
		createdAt:              s.CreatedAt,

		temporaryPasswordExpiresAt: s.TemporaryPasswordExpiresAt,
	}
}

// ----- Getters --------------------------------------------------------------

// ID returns the Person primary key.
func (p *Person) ID() ID { return p.id }

// Email returns the globally-unique email.
func (p *Person) Email() email.Address { return p.email }

// FirstName returns the given name.
func (p *Person) FirstName() string { return p.firstName }

// LastName returns the family name.
func (p *Person) LastName() string { return p.lastName }

// DisplayName returns the person's name as people read it ([JoinName] of the first and last name).
func (p *Person) DisplayName() string { return JoinName(p.firstName, p.lastName) }

// JoinName is a person's name as people read it, from a first and last name read without the
// aggregate (a list row): space-joined and trimmed, so a missing part leaves no stray space.
func JoinName(first, last string) string { return strings.TrimSpace(first + " " + last) }

// PasswordHash returns the Argon2id PHC string. Caller must NOT log this. The zero hash
// when the person has no credential ([Person.HasCredential]).
func (p *Person) PasswordHash() PasswordHash { return p.passwordHash }

// HasCredential reports whether the person has a password at all. An imported person has
// none until activation issues a temporary one ([NewAwaitingActivation]).
func (p *Person) HasCredential() bool { return !p.passwordHash.IsZero() }

// SecurityStamp returns the current per-Person stamp. JWT issuance embeds
// this; subsequent requests validate against the stored stamp.
func (p *Person) SecurityStamp() SecurityStamp { return p.securityStamp }

// IsActive reports whether the Person is active. A person is only ever made
// inactive or active again; nothing is deleted.
func (p *Person) IsActive() bool { return p.isActive }

// MaySignIn is THE predicate for "this person may be given a session": active,
// not globally suspended, and holding a credential (an imported person awaiting
// activation has none). Login (before the verify and again under the
// session insert's lock) and refresh both ask it, so a state added here cannot be
// forgotten on one path (a suspended person once signed in again for exactly that
// reason). Everything that answers "no" does so exactly like an unknown email on
// the anonymous routes.
func (p *Person) MaySignIn() bool {
	return p.isActive && !p.isGloballySuspended && p.HasCredential()
}

// CreatedAt returns the registration timestamp.
func (p *Person) CreatedAt() time.Time { return p.createdAt }

// IsGloballySuspended reports whether the Person is globally banned
// (rare — compliance, fraud, cross-tenant abuse). Distinct from
// [Person.IsActive] (deactivation) and Membership.Status (per-tenant).
func (p *Person) IsGloballySuspended() bool { return p.isGloballySuspended }

// GlobalSuspensionReason returns the audit reason supplied when
// GloballySuspend was called. Empty if not globally suspended.
func (p *Person) GlobalSuspensionReason() string { return p.globalSuspensionReason }

// GloballySuspendedAt returns the timestamp of the most recent global
// suspension. Zero if not currently suspended.
func (p *Person) GloballySuspendedAt() time.Time { return p.globallySuspendedAt }

// MustChangePassword reports whether the credential was provisioned by
// an admin/operator (BRD line 241, an admin reset included). True forces
// the change-password flow on the next sign-in; ChangePassword clears it.
func (p *Person) MustChangePassword() bool { return p.mustChangePassword }

// FailedLoginCount returns the current sliding-window failure count.
// Reset to 0 on successful login OR when [LockoutWindow] elapses since
// [Person.LastFailedLoginAt].
func (p *Person) FailedLoginCount() int { return p.failedLoginCount }

// LockedUntil returns the lockout-expiry timestamp; zero when never
// locked or after a successful login cleared it. The aggregate's
// [Person.IsLocked] is the canonical predicate — callers should not
// compare against `now` themselves.
func (p *Person) LockedUntil() time.Time { return p.lockedUntil }

// LastFailedLoginAt returns the timestamp of the most recent failed
// login attempt; zero when [Person.FailedLoginCount] is 0.
func (p *Person) LastFailedLoginAt() time.Time { return p.lastFailedLoginAt }

// IsLocked reports whether the account is currently locked as of `now`.
// Per security.md "Login flow ordering": login MUST consult this BEFORE
// bcrypt-verifying the supplied password, otherwise an attacker can
// distinguish locked-vs-unlocked accounts by timing.
func (p *Person) IsLocked(now time.Time) bool {
	if p.lockedUntil.IsZero() {
		return false
	}
	return now.Before(p.lockedUntil)
}

// ----- State transitions ----------------------------------------------------

// ChangePassword updates the password hash AND rotates the SecurityStamp.
//
// Stamp rotation invalidates all outstanding JWTs on next request — that's
// the security guarantee per `security.md` "SecurityStamp rotation triggers".
//
// Side-effect: clears [Person.MustChangePassword]. A self-initiated
// password change satisfies the BRD-line-241 forced-rotation gate.
//
// Idempotency: NOT idempotent. Each call rotates the stamp + emits an event.
func (p *Person) ChangePassword(newHash PasswordHash, now time.Time) error {
	if newHash.IsZero() {
		return fmt.Errorf("%w: new password hash required", ErrInvalid)
	}
	now = now.UTC()
	p.passwordHash = newHash
	p.securityStamp = NewSecurityStamp()
	p.mustChangePassword = false
	p.temporaryPasswordExpiresAt = time.Time{}
	p.recordEvent(PasswordChangedEvent{
		PersonID: p.id,
		At:       now,
	})
	return nil
}

// RotateSecurityStamp rotates the SecurityStamp because an authority fact of
// one of the Person's memberships changed (role assigned or revoked, permission
// overrides replaced, membership deactivated or reactivated). Every access token
// minted before now fails the stamp check with 401 stale_token on its next
// request; refresh-token families are NOT revoked (the event carries no
// family-revocation subscriber), so the BFF's silent refresh re-mints the token
// from the current roles and permissions. Credentials are untouched.
//
// reason MUST be non-empty (stable machine label for the audit trail).
// Idempotency: NOT idempotent. Each call rotates the stamp + emits an event.
func (p *Person) RotateSecurityStamp(reason string, now time.Time) error {
	if strings.TrimSpace(reason) == "" {
		return fmt.Errorf("%w: stamp rotation reason required for audit", ErrInvalid)
	}
	p.securityStamp = NewSecurityStamp()
	p.recordEvent(SecurityStampRotatedEvent{
		PersonID: p.id,
		Reason:   reason,
		At:       now.UTC(),
	})
	return nil
}

// UpdateProfile changes the Person's display name (FirstName + LastName).
//
// Validation mirrors [New]: both fields required, trimmed-non-empty, capped
// at nameMaxLen. No-op when both fields equal current values
// (idempotent — second call with same values emits no event).
//
// Emits [ProfileUpdatedEvent] with OLD + NEW values for audit /
// integration-event subscribers.
//
// Does NOT rotate SecurityStamp — profile changes are not a security
// boundary per `security.md` "SecurityStamp rotation triggers" (only
// password / role / permission / email / logout-all rotate).
func (p *Person) UpdateProfile(firstName, lastName string, now time.Time) error {
	// A full replace re-sends the stored values: a value equal to the stored one
	// (as stored, or once both are trimmed: a name saved before names were trimmed)
	// is unchanged and never re-checked, so an untouched save is always accepted.
	firstSame := firstName == p.firstName || strings.TrimSpace(firstName) == strings.TrimSpace(p.firstName)
	lastSame := lastName == p.lastName || strings.TrimSpace(lastName) == strings.TrimSpace(p.lastName)
	// Names are trimmed first, so the limit is measured on what is stored.
	firstName, lastName = strings.TrimSpace(firstName), strings.TrimSpace(lastName)
	if firstName == "" {
		return fmt.Errorf("%w: %w", ErrInvalid, humantext.Required("first_name"))
	}
	if lastName == "" {
		return fmt.Errorf("%w: %w", ErrInvalid, humantext.Required("last_name"))
	}
	if utf8.RuneCountInString(firstName) > nameMaxLen && !firstSame {
		return fmt.Errorf("%w: %w", ErrInvalid, humantext.TooLong("first_name"))
	}
	if utf8.RuneCountInString(lastName) > nameMaxLen && !lastSame {
		return fmt.Errorf("%w: %w", ErrInvalid, humantext.TooLong("last_name"))
	}
	if !firstSame {
		if err := humantext.Check("first_name", firstName); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalid, err)
		}
	}
	if !lastSame {
		if err := humantext.Check("last_name", lastName); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalid, err)
		}
	}
	if firstSame && lastSame {
		return nil
	}
	// A real change stores both names trimmed.
	old := struct{ first, last string }{p.firstName, p.lastName}
	p.firstName = firstName
	p.lastName = lastName
	p.recordEvent(ProfileUpdatedEvent{
		PersonID:     p.id,
		OldFirstName: old.first,
		OldLastName:  old.last,
		NewFirstName: firstName,
		NewLastName:  lastName,
		At:           now.UTC(),
	})
	return nil
}

// ResetPasswordByAdmin replaces the credential with a temporary password an
// administrator handed out (ADR 0078; ADR 0069 pending item 27, ADR 0068 D8): the
// new hash is stored, the SecurityStamp rotates (every access token of the person
// dies on its next request) and [Person.MustChangePassword] is set, so the person
// must replace the temporary password at the next sign-in. by is the person who
// reset it (a company admin or LeadKart staff), kept on the audit event; the
// temporary password itself never reaches the aggregate.
//
// The temporary password lives until expiresAt (review ACR-C2): sign-in refuses it from
// then on ([Person.TemporaryPasswordExpired]) and the admin resets again; changing the
// password ends the lifetime. The login lockout is cleared (review ACR-I3): it guarded the
// old password, which is gone, so the member signs in with the new one at once
// ([AccountUnlockedEvent] when there was a count or a lock to clear).
//
// Records [PasswordResetByAdminEvent] (the audit signal) and [PasswordChangedEvent]
// (the security signal the family-revocation and stamp-cache subscribers react to).
// Allowed on an inactive or suspended person: it only ever narrows what the old
// credential can do. NOT idempotent: each call rotates the stamp.
func (p *Person) ResetPasswordByAdmin(newHash PasswordHash, by ID, expiresAt, now time.Time) error {
	if newHash.IsZero() {
		return fmt.Errorf("%w: new password hash required", ErrInvalid)
	}
	if by.IsZero() {
		return fmt.Errorf("%w: the resetting person is required for audit", ErrInvalid)
	}
	if by == p.id {
		return fmt.Errorf("%w: a person cannot reset their own password; they change it", ErrInvalid)
	}
	if !expiresAt.After(now) {
		return fmt.Errorf("%w: a temporary password needs a lifetime", ErrInvalid)
	}
	now = now.UTC()
	p.passwordHash = newHash
	p.securityStamp = NewSecurityStamp()
	p.mustChangePassword = true
	p.temporaryPasswordExpiresAt = expiresAt.UTC()
	p.recordEvent(PasswordResetByAdminEvent{PersonID: p.id, By: by, At: now})
	p.recordEvent(PasswordChangedEvent{PersonID: p.id, At: now})
	p.RegisterSuccessfulLogin(now) // clears the count and the lock, recording the unlock
	return nil
}

// InitialPasswordIssue is where the initial password of a returning person comes from (ADR
// 0078, re-review RR-C1): the company they join (TenantID, MembershipID, both required) and
// the person who typed it (By; empty when no person is behind the call, an onboarding run
// through the command alone). Kept on the audit event; the password never reaches the
// aggregate.
type InitialPasswordIssue struct {
	TenantID     string
	MembershipID string
	By           ID
}

// IssueInitialPassword replaces the credential of a person who joins a company while active
// in none (ADR 0078, re-review RR-C1, OOS-1): accounts are admin-managed, so the joining
// company's admin issues the person's password, as for a brand-new person. Whatever the
// person had (a password they chose, another company's initial or temporary password, known
// to that company's admin) stops signing in: the new hash is stored, the SecurityStamp
// rotates, [Person.MustChangePassword] is set and the password lives until expiresAt like an
// admin reset's; the login lockout is cleared (it guarded the old password). The caller
// revokes every refresh family in the same transaction.
//
// Records [InitialPasswordIssuedEvent] (the audit: whose, by which company, never the value)
// and [PasswordChangedEvent] (the security signal). Refused with [ErrInvalid] for a zero hash,
// a missing company or membership, an issuer who is the person, or no lifetime. NOT
// idempotent: each call rotates the stamp.
func (p *Person) IssueInitialPassword(newHash PasswordHash, issue InitialPasswordIssue, expiresAt, now time.Time) error {
	switch {
	case newHash.IsZero():
		return fmt.Errorf("%w: new password hash required", ErrInvalid)
	case issue.TenantID == "" || issue.MembershipID == "":
		return fmt.Errorf("%w: the joining company and membership are required for audit", ErrInvalid)
	case issue.By == p.id:
		return fmt.Errorf("%w: a person cannot issue their own initial password", ErrInvalid)
	case !expiresAt.After(now):
		return fmt.Errorf("%w: an initial password needs a lifetime", ErrInvalid)
	}
	now = now.UTC()
	p.passwordHash = newHash
	p.securityStamp = NewSecurityStamp()
	p.mustChangePassword = true
	p.temporaryPasswordExpiresAt = expiresAt.UTC()
	p.recordEvent(InitialPasswordIssuedEvent{PersonID: p.id, TenantID: issue.TenantID, MembershipID: issue.MembershipID, By: issue.By, At: now})
	p.recordEvent(PasswordChangedEvent{PersonID: p.id, At: now})
	p.RegisterSuccessfulLogin(now) // clears the count and the lock, recording the unlock
	return nil
}

// TemporaryPasswordExpiresAt is when the admin-issued temporary password stops signing
// in; zero when the password is the person's own (ADR 0078, review ACR-C2).
func (p *Person) TemporaryPasswordExpiresAt() time.Time { return p.temporaryPasswordExpiresAt }

// TemporaryPasswordExpired reports whether the person's password is an admin-issued
// temporary one whose lifetime is over at now: sign-in refuses it.
func (p *Person) TemporaryPasswordExpired(now time.Time) bool {
	return !p.temporaryPasswordExpiresAt.IsZero() && !now.Before(p.temporaryPasswordExpiresAt)
}

// ExpireTemporaryPassword ends a still-valid temporary password at now (the member left
// the company whose admin issued it; joining another company replaces the whole credential,
// [Person.IssueInitialPassword]): whoever was told it can
// no longer sign in with it. Reports whether there was one to end; the caller persists
// only then.
func (p *Person) ExpireTemporaryPassword(now time.Time) bool {
	if p.temporaryPasswordExpiresAt.IsZero() || p.TemporaryPasswordExpired(now) {
		return false
	}
	p.temporaryPasswordExpiresAt = now.UTC()
	return true
}

// ErrSameEmail is the refusal of an email change to the address the person
// already has: nothing would change, so nothing is recorded.
var ErrSameEmail = errs.New(errs.KindInvalidInput, "person", "the new email is the person's current email")

// EmailChange is how an email change came about, carried on its audit event:
// By is the person who applied it (the admin who edited it, the approver of a
// request, LeadKart staff); RequestID is the approved email-change request (empty
// for a direct edit). NotifyTenantID and NotifyMembershipID name the membership
// whose inbox is told (empty when the person has no membership to tell).
type EmailChange struct {
	By                 ID
	RequestID          string
	NotifyTenantID     string
	NotifyMembershipID string
}

// ChangeEmail replaces the sign-in email (ADR 0078: an admin's direct edit, or the
// approval of the person's own request). The SecurityStamp rotates, so every access
// token of the person dies on its next request; the caller revokes every refresh
// family in the same unit of work, so the person signs in again everywhere with the
// new address. Records [EmailChangedEvent] with the old and new address and how the
// change came about.
//
// CALLER INVARIANT: emails are globally unique. The caller checks the new address is
// free before calling; the repository refuses a duplicate that races in
// ([ErrEmailTaken]).
//
// Refused with [ErrSameEmail] when the address is the current one, and with
// [ErrInvalid] for a zero address or a missing author. A person never applies a
// change to their own email: by must not be the person.
func (p *Person) ChangeEmail(newEmail email.Address, how EmailChange, now time.Time) error {
	if newEmail.IsZero() {
		return fmt.Errorf("%w: new email required", ErrInvalid)
	}
	if how.By.IsZero() {
		return fmt.Errorf("%w: the person applying the change is required for audit", ErrInvalid)
	}
	if how.By == p.id {
		return fmt.Errorf("%w: a person cannot apply a change to their own email", ErrInvalid)
	}
	if newEmail.String() == p.email.String() {
		return ErrSameEmail
	}
	now = now.UTC()
	old := p.email
	p.email = newEmail
	p.securityStamp = NewSecurityStamp()
	p.recordEvent(EmailChangedEvent{
		PersonID:           p.id,
		OldEmail:           old,
		NewEmail:           newEmail,
		By:                 how.By,
		RequestID:          how.RequestID,
		NotifyTenantID:     how.NotifyTenantID,
		NotifyMembershipID: how.NotifyMembershipID,
		At:                 now,
	})
	return nil
}

// GloballySuspend marks the Person as globally banned across every
// tenant. Rare action — compliance violation, fraud, cross-tenant
// abuse. Distinct from
// Membership.Deactivate (per-tenant; Person can still log into
// other tenants).
//
// Effects:
//   - isGloballySuspended → true; reason recorded for audit.
//   - SecurityStamp rotated (invalidates every outstanding JWT
//     immediately per security.md "SecurityStamp rotation triggers").
//   - Login flow MUST reject suspended Persons before password verify.
//
// reason MUST be non-empty (audit requirement). Idempotent only when
// reason matches existing suspension; rejected on conflicting reason
// (audit-trail integrity).
func (p *Person) GloballySuspend(reason string, now time.Time) error {
	reason = strings.TrimSpace(reason) // stored and emitted trimmed
	if reason == "" {
		return fmt.Errorf("%w: global suspension reason required for audit", ErrInvalid)
	}
	if err := humantext.CheckChanged("reason", p.globalSuspensionReason, reason); err != nil { // a replay of the stored reason stays idempotent
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if p.isGloballySuspended {
		if strings.TrimSpace(p.globalSuspensionReason) == reason { // a reason stored before trimming still matches
			return nil
		}
		return fmt.Errorf("%w: person already suspended (reason: %q)", ErrInvalid, p.globalSuspensionReason)
	}
	now = now.UTC()
	p.isGloballySuspended = true
	p.globalSuspensionReason = reason
	p.globallySuspendedAt = now
	p.securityStamp = NewSecurityStamp()
	p.recordEvent(GloballySuspendedEvent{
		PersonID: p.id,
		Reason:   reason,
		At:       now,
	})
	return nil
}

// LiftGlobalSuspension reverses a previous global suspension.
// Operator action; SecurityStamp NOT rotated again on lift (rotation
// already happened at suspension time; lifting just clears the flag).
//
// Idempotent: no-op when not currently suspended.
func (p *Person) LiftGlobalSuspension(now time.Time) error {
	if !p.isGloballySuspended {
		return nil
	}
	p.isGloballySuspended = false
	p.globalSuspensionReason = ""
	p.globallySuspendedAt = time.Time{}
	p.recordEvent(GlobalSuspensionLiftedEvent{
		PersonID: p.id,
		At:       now.UTC(),
	})
	return nil
}

// MarkPasswordChanged clears [Person.MustChangePassword] without
// rotating the credential or the SecurityStamp.
//
// Used by the login flow when an operator-provisioned credential was
// verified successfully + the v0.3 strict-middleware enforcement
// (forced redirect to change-password) lands. v0.2 doesn't call this —
// the flag is cleared via the change-password path instead. Kept on the
// aggregate so the future middleware lands without re-opening domain.
//
// No-op when already false.
func (p *Person) MarkPasswordChanged() {
	if !p.mustChangePassword {
		return
	}
	p.mustChangePassword = false
	p.temporaryPasswordExpiresAt = time.Time{}
}

// RegisterFailedLogin records a failed login attempt + applies the
// NIST 800-63B §5.2.2 lockout rule. Caller supplies `now` so the
// sliding-window arithmetic stays deterministic + testable (no
// wall-clock lookup inside the aggregate for hot-path counters).
//
// Sliding-window semantics:
//   - If `now` is more than [LockoutWindow] after the last failure,
//     the counter is RESET to 1 (the current attempt) rather than
//     incremented — older failures don't accumulate.
//   - Otherwise, increment.
//   - If the new count reaches [MaxFailedLogins], set
//     [Person.LockedUntil] to now+LockoutDuration + emit
//     [PersonAccountLockedEvent].
//
// Does NOT rotate SecurityStamp — a failed login is not a credential
// change. The outbox event lets SIEM subscribers correlate the
// lockout with the IP / device.
//
// Idempotency: NOT idempotent. Each call advances state.
func (p *Person) RegisterFailedLogin(now time.Time) {
	// Sliding-window reset — if the previous failure is outside the
	// window, the current attempt is "the first" of a fresh window. Also
	// clear a now-expired lockout left from a prior window: lockedUntil is
	// otherwise cleared only on successful login, so without this a fresh
	// run of failures could never re-lock.
	if !p.lastFailedLoginAt.IsZero() && now.Sub(p.lastFailedLoginAt) > LockoutWindow {
		p.failedLoginCount = 0
		if !p.lockedUntil.IsZero() && !now.Before(p.lockedUntil) {
			p.lockedUntil = time.Time{}
		}
	}
	p.failedLoginCount++
	p.lastFailedLoginAt = now
	// Gate on !IsLocked(now), NOT lockedUntil.IsZero(): an expired prior
	// lockout leaves lockedUntil non-zero-but-past, which must still allow
	// re-locking. IsLocked goes false once the duration elapses.
	if p.failedLoginCount >= MaxFailedLogins && !p.IsLocked(now) {
		p.lockedUntil = now.Add(LockoutDuration)
		p.recordEvent(AccountLockedEvent{
			PersonID:    p.id,
			LockedUntil: p.lockedUntil,
			FailedCount: p.failedLoginCount,
			At:          now,
		})
	}
}

// RegisterSuccessfulLogin clears the failed-login counter + the
// lockout-expiry. If the account was previously locked OR carried a
// positive failure count, emits [PersonAccountUnlockedEvent] so SIEM
// subscribers + audit can correlate the recovery.
//
// Does NOT rotate SecurityStamp — a successful login doesn't change
// the credential, only refreshes its statistical state.
//
// Idempotency: callable any number of times; no-op when the counter
// + lockout state is already clear.
func (p *Person) RegisterSuccessfulLogin(now time.Time) {
	hadFailures := p.failedLoginCount > 0 || !p.lockedUntil.IsZero()
	p.failedLoginCount = 0
	p.lockedUntil = time.Time{}
	p.lastFailedLoginAt = time.Time{}
	if hadFailures {
		p.recordEvent(AccountUnlockedEvent{
			PersonID: p.id,
			At:       now.UTC(),
		})
	}
}

// ----- Event handling -------------------------------------------------------

// PullEvents drains recorded events. See tenant.PullEvents for semantics.
func (p *Person) PullEvents() []Event {
	if len(p.events) == 0 {
		return nil
	}
	out := p.events
	p.events = nil
	return out
}

func (p *Person) recordEvent(e Event) {
	p.events = append(p.events, e)
}
