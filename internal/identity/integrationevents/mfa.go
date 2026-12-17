package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// Staff two-step sign-in (production lane Tasks 14 and 15, ADR staff-two-step): one event per fact
// (ADR 0083), each written to the outbox in the transaction that made the fact. A factor is a
// person's, not a company's, so these are platform events. None carries a secret, a code or a
// recovery code: only that the fact happened, to whom, and when.

// MfaEnrolledV1 is a person confirming a new second factor (at sign-in or from Security); their
// ten recovery codes were issued in the same transaction.
type MfaEnrolledV1 struct {
	platformMarker

	PersonID uuid.UUID `json:"person_id"`
	FactorID uuid.UUID `json:"factor_id"`
	// AtSignIn is true for an enrolment the sign-in forced, false for one from Security.
	AtSignIn bool `json:"at_sign_in"`
	// NotifyTenantID and NotifyMembershipID name the inbox told of an enrolment from Security (the
	// session's login; empty at sign-in, which tells nobody: the person is there).
	NotifyTenantID     string    `json:"notify_tenant_id,omitempty"`
	NotifyMembershipID string    `json:"notify_membership_id,omitempty"`
	OccurredAtUTC      time.Time `json:"occurred_at_utc"`
}

// Topic implements [Event].
func (MfaEnrolledV1) Topic() string { return "identity.mfa_enrolled.v1" }

// OccurredAt implements [Event].
func (e MfaEnrolledV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// MfaRecoveryCodeUsedV1 is a recovery code spent in place of an authenticator code (at sign-in or a
// step-up). CodesLeft is the live codes the factor still holds; the notifications module tells the
// person in their inbox (a security notice: someone who is not them may hold their codes).
type MfaRecoveryCodeUsedV1 struct {
	platformMarker

	PersonID  uuid.UUID `json:"person_id"`
	FactorID  uuid.UUID `json:"factor_id"`
	CodesLeft int       `json:"codes_left"`
	// NotifyTenantID and NotifyMembershipID name the inbox told: the login the code was given on.
	NotifyTenantID     string    `json:"notify_tenant_id,omitempty"`
	NotifyMembershipID string    `json:"notify_membership_id,omitempty"`
	OccurredAtUTC      time.Time `json:"occurred_at_utc"`
}

// Topic implements [Event].
func (MfaRecoveryCodeUsedV1) Topic() string { return "identity.mfa_recovery_code_used.v1" }

// OccurredAt implements [Event].
func (e MfaRecoveryCodeUsedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// MfaResetV1 is LeadKart staff resetting a person's second factor (a lost phone, from the platform
// surface): the factor and its codes were revoked and every session of the person ended, in one
// transaction; the next sign-in enrols again where the mode asks. ByPersonID is the staff member (the nil uuid: the
// operator command cmd/mfa-reset, run on the server).
// The notifications module tells the person (a security notice).
type MfaResetV1 struct {
	platformMarker

	PersonID   uuid.UUID `json:"person_id"`
	FactorID   uuid.UUID `json:"factor_id"`
	ByPersonID uuid.UUID `json:"by_person_id"`
	// NotifyTenantID and NotifyMembershipID name the inbox told: the person's Active membership of
	// the lowest company id (empty: none).
	NotifyTenantID     string    `json:"notify_tenant_id,omitempty"`
	NotifyMembershipID string    `json:"notify_membership_id,omitempty"`
	OccurredAtUTC      time.Time `json:"occurred_at_utc"`
}

// Topic implements [Event].
func (MfaResetV1) Topic() string { return "identity.mfa_reset.v1" }

// OccurredAt implements [Event].
func (e MfaResetV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// MfaRecoveryCodesRegeneratedV1 is a person replacing their recovery codes (from Security, after a
// step-up): every earlier code was revoked in the same transaction.
type MfaRecoveryCodesRegeneratedV1 struct {
	platformMarker

	PersonID uuid.UUID `json:"person_id"`
	FactorID uuid.UUID `json:"factor_id"`
	// NotifyTenantID and NotifyMembershipID name the inbox told: the session's login.
	NotifyTenantID     string    `json:"notify_tenant_id,omitempty"`
	NotifyMembershipID string    `json:"notify_membership_id,omitempty"`
	OccurredAtUTC      time.Time `json:"occurred_at_utc"`
}

// Topic implements [Event].
func (MfaRecoveryCodesRegeneratedV1) Topic() string {
	return "identity.mfa_recovery_codes_regenerated.v1"
}

// OccurredAt implements [Event].
func (e MfaRecoveryCodesRegeneratedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// MfaCodeLockoutV1 is the lock on a person's second-factor codes that every tenth wrong code in a row
// sets, at sign-in after a right password or stepping up inside a session (review sec2 I-3, round 4): the
// strongest sign this system sees that someone holds the person's password or session. One per lock,
// committed with it; a lock of wrong passwords alone is never one. Streak is how many such locks in a row
// this one is (1 the first); each doubles the next lock's length, up to a day. The notifications module
// tells the person (a security notice).
type MfaCodeLockoutV1 struct {
	platformMarker

	PersonID    uuid.UUID `json:"person_id"`
	FactorID    uuid.UUID `json:"factor_id"`
	LockedUntil time.Time `json:"locked_until"`
	Streak      int       `json:"streak"`
	// NotifyTenantID and NotifyMembershipID name the inbox told: the login the codes were given on.
	NotifyTenantID     string    `json:"notify_tenant_id,omitempty"`
	NotifyMembershipID string    `json:"notify_membership_id,omitempty"`
	OccurredAtUTC      time.Time `json:"occurred_at_utc"`
}

// Topic implements [Event].
func (MfaCodeLockoutV1) Topic() string { return "identity.mfa_code_lockout.v1" }

// OccurredAt implements [Event].
func (e MfaCodeLockoutV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// MfaWrongCodesV1 is a right code ending a count of five or more wrong ones that no lock told (round 5,
// F1b): guesses that stop short of the lock would otherwise leave no trace once the person signs in or
// steps up. Written in the transaction of what the right code opened. WrongCodes is how many; AfterLock
// says they came after a lock, which told the ones before it ([MfaCodeLockoutV1]). The notifications
// module tells the person (a security notice).
type MfaWrongCodesV1 struct {
	platformMarker

	PersonID   uuid.UUID `json:"person_id"`
	FactorID   uuid.UUID `json:"factor_id"`
	WrongCodes int       `json:"wrong_codes"`
	AfterLock  bool      `json:"after_lock"`
	// NotifyTenantID and NotifyMembershipID name the inbox told: the login the right code was given on.
	NotifyTenantID     string    `json:"notify_tenant_id,omitempty"`
	NotifyMembershipID string    `json:"notify_membership_id,omitempty"`
	OccurredAtUTC      time.Time `json:"occurred_at_utc"`
}

// Topic implements [Event].
func (MfaWrongCodesV1) Topic() string { return "identity.mfa_wrong_codes.v1" }

// OccurredAt implements [Event].
func (e MfaWrongCodesV1) OccurredAt() time.Time { return e.OccurredAtUTC }

var (
	_ Platform = MfaEnrolledV1{}
	_ Platform = MfaRecoveryCodeUsedV1{}
	_ Platform = MfaResetV1{}
	_ Platform = MfaRecoveryCodesRegeneratedV1{}
	_ Platform = MfaCodeLockoutV1{}
	_ Platform = MfaWrongCodesV1{}

	_ = register(MfaEnrolledV1{})
	_ = register(MfaRecoveryCodeUsedV1{})
	_ = register(MfaResetV1{})
	_ = register(MfaRecoveryCodesRegeneratedV1{})
	_ = register(MfaCodeLockoutV1{})
	_ = register(MfaWrongCodesV1{})
)
