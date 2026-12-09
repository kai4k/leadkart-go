// Package person defines the Person aggregate — global identity in
// LeadKart's Auth0/Entra-ID-style identity model (per LeadKart .NET
// `multi-tenancy.md` "Identity model" doctrine).
//
// Person is NOT tenant-scoped. One Person can hold many TenantMemberships
// across tenants, and may be Active in several at once (ADR 0079).
//
// Aggregate composition:
//   - [ID]: UUIDv7 primary key.
//   - [email.Address]: globally unique system-wide.
//   - First/last name: profile data; stored on Person not Membership.
//   - The failed-login counter and lock (a failure counts against the email; a lock blocks
//     every membership) and the one current session (one device at a time).
//   - IsActive: rare global suspension (compliance/fraud/operator action).
//
// The credential is NOT the person's (ADR 0079 amendment, 2026-12-09): each membership has its
// own login (login.Login: password, forced change, temporary lifetime, security stamp). The
// [PasswordHash] and [SecurityStamp] value objects stay defined here (credential.go).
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
	isActive               bool
	isGloballySuspended    bool      // rare global ban — compliance / fraud / cross-tenant abuse
	globalSuspensionReason string    // populated when isGloballySuspended; cleared on Lift
	globallySuspendedAt    time.Time // zero unless suspended; reset on Lift
	failedLoginCount       int       // NIST 800-63B §5.2.2 sliding-window counter
	lockedUntil            time.Time // zero unless locked + LockedUntil > now
	lastFailedLoginAt      time.Time // drives the sliding-window reset
	currentSession         SessionID // the one signed-in device (zero: never signed in)
	createdAt              time.Time
	events                 []Event
}

// New constructs a brand-new Person: the email and the name. The person holds no credential:
// since the ADR 0079 amendment (2026-12-09) a login is a membership's (login.Login), so a person
// signs in to a company with that company's password. Returns [ErrInvalid] (wrapped) on invariant
// violation; records [CreatedEvent].
func New(id ID, e email.Address, firstName, lastName string, now time.Time) (*Person, error) {
	p, err := newPerson(id, e, firstName, lastName, now)
	if err != nil {
		return nil, err
	}
	p.recordEvent(CreatedEvent{
		PersonID:  id,
		Email:     e,
		FirstName: p.firstName,
		LastName:  p.lastName,
		At:        p.createdAt,
	})
	return p, nil
}

// NewAwaitingActivation constructs a Person added by a bulk import (plan 2026-12-07): the same
// rules as [New], but no event (the import records one integration event per chunk). Active (an
// imported member who is not yet activated is an eligible reporting manager, pre-flight F16); the
// membership has no login until activation issues one.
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

// newPerson is the one body of the constructors: the id, email and name invariants, active, no
// event.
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
		id:        id,
		email:     e,
		firstName: firstName,
		lastName:  lastName,
		isActive:  true,
		createdAt: now.UTC(),
	}, nil
}

// Snapshot is the persistence-layer DTO consumed by [UnmarshalFromDB].
type Snapshot struct {
	ID                     ID
	Email                  email.Address
	FirstName              string
	LastName               string
	IsActive               bool
	IsGloballySuspended    bool
	GlobalSuspensionReason string
	GloballySuspendedAt    time.Time
	FailedLoginCount       int
	LockedUntil            time.Time
	LastFailedLoginAt      time.Time
	CurrentSession         SessionID
	CreatedAt              time.Time
}

// UnmarshalFromDB re-hydrates a Person from persistence. Used ONLY by
// the repository on read paths — does NOT re-validate (TDL canon).
func UnmarshalFromDB(s Snapshot) *Person {
	return &Person{
		id:                     s.ID,
		email:                  s.Email,
		firstName:              s.FirstName,
		lastName:               s.LastName,
		isActive:               s.IsActive,
		isGloballySuspended:    s.IsGloballySuspended,
		globalSuspensionReason: s.GlobalSuspensionReason,
		globallySuspendedAt:    s.GloballySuspendedAt,
		failedLoginCount:       s.FailedLoginCount,
		lockedUntil:            s.LockedUntil,
		lastFailedLoginAt:      s.LastFailedLoginAt,
		currentSession:         s.CurrentSession,
		createdAt:              s.CreatedAt,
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

// IsActive reports whether the Person is active. A person is only ever made
// inactive or active again; nothing is deleted.
func (p *Person) IsActive() bool { return p.isActive }

// MaySignIn is THE predicate for "this person may be given a session": active and not
// globally suspended. The credential is the membership's (login.Login.HasCredential). Login
// (before the verify and again under the session insert's lock), refresh and the per-request
// session guard all ask it, so a state added here cannot be forgotten on one path (a suspended
// person once signed in again for exactly that reason). Everything that answers "no" does so
// exactly like an unknown email on the anonymous routes.
func (p *Person) MaySignIn() bool {
	return p.isActive && !p.isGloballySuspended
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

// ChangeEmail replaces the person's email: LeadKart staff re-address the person in every company
// at once (ADR 0078's platform edit). A company's change of its own member's email moves only that
// membership to the person holding the new address (ADR 0079 amendment, goal 5;
// membership.Membership.MoveToPerson), never this. The caller rotates the stamp of every login of
// the person and revokes every refresh family in the same unit of work, so the person signs in
// again everywhere with the new address. Records [EmailChangedEvent] with the old and new address
// and how the change came about.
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
