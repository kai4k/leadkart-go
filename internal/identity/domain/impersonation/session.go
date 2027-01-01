// Package impersonation provides the platform-operator impersonation
// session primitives — Session value type + Store interface +
// validation constants.
//
// Per ADR 0051 (Wave 9.1b): MOVED from `internal/common/impersonation/`
// to `internal/identity/domain/impersonation/` because the surface is
// Identity-only (consumed by CreateImpersonationSession / End /
// ListSessions handlers exclusively). TDL single-module rule: domain
// types + ports live with the consuming module.
//
// Per LeadKart .NET `multi-tenancy.md` "Impersonation": session-based
// flow modelled on AWS IAM AssumeRole + Stripe Connect Stripe-Account
// + GitHub Enterprise "Sign in as" + Salesforce Login As. Reason is
// captured ONCE at session creation, not per-request — the
// X-Impersonation-Session-Id header carries the session into each
// downstream request.
//
// The Store lives in Postgres (identity.impersonation_sessions,
// adapters.ImpersonationStorePG): a session survives a deploy and is the same
// on every replica, and an ended session is kept with its end and reason. The
// test fake is identitytest.ImpersonationMemoryStore, held to the same contract
// (identitytest.ImpersonationStoreContract).
package impersonation

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/humantext"
)

// ID names one session (a UUIDv7).
type ID string

// ----- Session value type ---------------------------------------------------

// Session captures one operator's impersonation grant against one
// tenant. Immutable post-construction.
//
// Lifetime: bounded by ExpiresAt. A lookup treats an expired session
// as gone; the janitor takes it out and writes its end event (review AUD N2-4).
type Session struct {
	id             ID
	operatorID     string
	targetTenantID string
	reason         string
	createdAt      time.Time
	expiresAt      time.Time
	// operatorSuperUser is the operator's Super Admin flag at the session's start (the session token is
	// downgraded), kept for the end event of a session the process ends itself.
	operatorSuperUser bool
}

// EndReason says why a session ended (identity.impersonation_ended.v1 end_reason, review AUD N-2).
type EndReason string

const (
	// EndedByOperator means the operator ended it (DELETE /platform/impersonation/sessions/{id}).
	EndedByOperator EndReason = "ended_by_operator"
	// EndExpired means it outlived its expiry; the janitor takes it out and writes the event.
	EndExpired EndReason = "expired"
	// EndStampRotated means the operator's security stamp rotated (password change, global suspend, ...),
	// noticed when the session token is next used.
	EndStampRotated EndReason = "stamp_rotated"
	// EndSignedInElsewhere means the operator signed in on another device, noticed when the session token is
	// next used.
	EndSignedInElsewhere EndReason = "signed_in_elsewhere"
	// EndNotStarted means the start event could not be written, so the session was taken back before
	// any token left the command: no end event names it, it never started.
	EndNotStarted EndReason = "not_started"
)

// ----- Sentinels ------------------------------------------------------------

// ErrSessionNotFound is returned by [Store.Get] when no matching
// session exists OR the session has expired (treated as absent).
var ErrSessionNotFound = errors.New("impersonation: session not found")

// ErrInvalidSession surfaces from [NewSession] on malformed input
// (missing operator/target/reason, reason too short, duration out of
// bounds).
var ErrInvalidSession = errors.New("impersonation: invalid session")

// ----- Construction --------------------------------------------------------

// MinReasonLength matches the .NET "≥10 chars" canon — short reasons
// like "test" don't satisfy the audit requirement under DPDP §12 +
// SOC2 CC4.1.
const MinReasonLength = 10

// MaxDuration caps session length at 4 hours per Salesforce Login As
// + Stripe Connect canon — long-lived impersonation sessions are an
// anti-pattern (operator forgets, attacker gets unbounded window).
const MaxDuration = 4 * time.Hour

// DefaultDuration is the recommended starting point — 30 minutes is
// long enough for diagnostic work + short enough to limit blast
// radius if an operator abandons the session.
const DefaultDuration = 30 * time.Minute

// NewSession constructs a fresh impersonation session. The caller supplies the session ID
// (a UUIDv7: locality + ordering for audit-trail lookups).
//
// duration <= 0 is treated as DefaultDuration. duration > MaxDuration
// is rejected.
func NewSession(id ID, operatorID, targetTenantID, reason string, duration time.Duration, now time.Time) (Session, error) {
	if id == "" {
		return Session{}, errors.New("impersonation: session id required")
	}
	if operatorID == "" {
		return Session{}, errors.New("impersonation: operator id required")
	}
	if targetTenantID == "" {
		return Session{}, errors.New("impersonation: target tenant id required")
	}
	// Measured and stored after trimming: ten spaces are not an audit reason.
	reason = strings.TrimSpace(reason)
	if utf8.RuneCountInString(reason) < MinReasonLength {
		return Session{}, errors.New("impersonation: reason too short — DPDP / SOC2 audit minimum 10 chars")
	}
	if err := humantext.Check("reason", reason); err != nil {
		return Session{}, err
	}
	if duration <= 0 {
		duration = DefaultDuration
	}
	if duration > MaxDuration {
		return Session{}, errors.New("impersonation: duration exceeds max (4h)")
	}
	return Session{
		id:             id,
		operatorID:     operatorID,
		targetTenantID: targetTenantID,
		reason:         reason,
		createdAt:      now.UTC(),
		expiresAt:      now.UTC().Add(duration),
	}, nil
}

// UnmarshalSessionFromDB rehydrates a [Session] from persisted fields —
// used by the Postgres store. Direct construction skips invariant
// validation; callers MUST source from trusted storage.
func UnmarshalSessionFromDB(id ID, operatorID, targetTenantID, reason string, createdAt, expiresAt time.Time, operatorSuperUser bool) Session {
	return Session{
		id:                id,
		operatorID:        operatorID,
		targetTenantID:    targetTenantID,
		reason:            reason,
		createdAt:         createdAt.UTC(),
		expiresAt:         expiresAt.UTC(),
		operatorSuperUser: operatorSuperUser,
	}
}

// WithOperatorSuperUser is s, remembering the operator's Super Admin flag at the start.
func (s Session) WithOperatorSuperUser(superUser bool) Session {
	s.operatorSuperUser = superUser
	return s
}

// OperatorIsSuperUser is the operator's Super Admin flag at the session's start.
func (s Session) OperatorIsSuperUser() bool { return s.operatorSuperUser }

// ID returns the session UUIDv7.
func (s Session) ID() ID { return s.id }

// OperatorID returns the operator's PersonID.
func (s Session) OperatorID() string { return s.operatorID }

// TargetTenantID returns the tenant the operator is acting as.
func (s Session) TargetTenantID() string { return s.targetTenantID }

// Reason returns the audit reason supplied at session creation.
func (s Session) Reason() string { return s.reason }

// CreatedAt returns the creation timestamp (UTC).
func (s Session) CreatedAt() time.Time { return s.createdAt }

// ExpiresAt returns the absolute expiry timestamp (UTC).
func (s Session) ExpiresAt() time.Time { return s.expiresAt }

// IsExpired reports whether the session has aged past its TTL.
func (s Session) IsExpired(now time.Time) bool {
	return !now.Before(s.expiresAt)
}

// ----- Store contract -------------------------------------------------------

// Store is the impersonation-session persistence contract. Production keeps
// sessions in Postgres (adapters.ImpersonationStorePG); a write joins the
// caller's unit of work when there is one, so a session and its start or end
// event commit together. identitytest.ImpersonationStoreContract pins what every
// implementation shares.
type Store interface {
	// Add persists a fresh session.
	Add(ctx context.Context, s Session) error

	// GetByID retrieves a session by ID, or [ErrSessionNotFound] if
	// missing or expired. Implementations MUST treat expired sessions
	// as absent (no separate "expired" branch).
	GetByID(ctx context.Context, id ID) (Session, error)

	// Remove ends a session at once, for reason: it takes the session out (live or expired) and
	// returns it, atomically; the Postgres store keeps the row, marked ended with the reason. Of
	// two concurrent Removes of one session one gets it and the other [ErrSessionNotFound] (also
	// for a missing session), so a session is ended, and its end event written, once (review AUD
	// N-2, N2-4).
	Remove(ctx context.Context, id ID, reason EndReason) (Session, error)

	// ListByOperator returns every active (non-expired) session for
	// the supplied operator. Used by GET .../impersonation/sessions —
	// operators see their OWN sessions only. A lookup changes nothing: an expired session is
	// skipped, not removed (review AUD N2-4).
	ListByOperator(ctx context.Context, operatorID string) ([]Session, error)

	// ListExpired returns every expired session still in the store, for the janitor that takes each
	// out (Remove) and writes its end event, reason expired (review AUD N2-4).
	ListExpired(ctx context.Context) ([]Session, error)
}
