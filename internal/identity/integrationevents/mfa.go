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
	AtSignIn      bool      `json:"at_sign_in"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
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

	PersonID      uuid.UUID `json:"person_id"`
	FactorID      uuid.UUID `json:"factor_id"`
	CodesLeft     int       `json:"codes_left"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic implements [Event].
func (MfaRecoveryCodeUsedV1) Topic() string { return "identity.mfa_recovery_code_used.v1" }

// OccurredAt implements [Event].
func (e MfaRecoveryCodeUsedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

var (
	_ Platform = MfaEnrolledV1{}
	_ Platform = MfaRecoveryCodeUsedV1{}

	_ = register(MfaEnrolledV1{})
	_ = register(MfaRecoveryCodeUsedV1{})
)
