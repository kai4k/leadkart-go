package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// ImpersonationStartedV1 — a LeadKart operator opened an impersonation session into a company (ADR
// 0045): who, which session, which company, why, until when, and whether the operator is the Super
// Admin (the session token is downgraded, so the flag rides here). Written in the session command's
// own transaction before the token is handed out: no event, no session (ADR 0087 decision 4).
//
// Platform-scoped: the session is the operator's, and the company's own feed never names the operator
// (ADR 0076); the platform trail and the audit row of this event carry it.
type ImpersonationStartedV1 struct {
	platformMarker

	SessionID           uuid.UUID `json:"session_id"`
	OperatorPersonID    uuid.UUID `json:"operator_person_id"`
	TargetTenantID      uuid.UUID `json:"target_tenant_id"`
	Reason              string    `json:"reason"`
	OperatorIsSuperUser bool      `json:"operator_is_super_user"`
	ExpiresAtUTC        time.Time `json:"expires_at_utc"`
	OccurredAtUTC       time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (ImpersonationStartedV1) Topic() string { return "identity.impersonation_started.v1" }

// OccurredAt returns the domain timestamp.
func (e ImpersonationStartedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// ImpersonationEndedV1 — an impersonation session ended (ADR 0045): the session, the operator, the
// company, the reason it was opened for, the operator's Super Admin flag, and why it ended (EndReason,
// review AUD N-2): the operator ended it (written in the end command's transaction: no event, the session
// stays open), or the process noticed it was over (expired, the operator's stamp rotated, the operator
// signed in elsewhere: written when noticed, the session already gone). A session lost to a restart has
// no end event; its start event names its expiry (ADR 0087 decision 4).
type ImpersonationEndedV1 struct {
	platformMarker

	SessionID           uuid.UUID `json:"session_id"`
	OperatorPersonID    uuid.UUID `json:"operator_person_id"`
	TargetTenantID      uuid.UUID `json:"target_tenant_id"`
	Reason              string    `json:"reason"`
	OperatorIsSuperUser bool      `json:"operator_is_super_user"`
	// EndReason is why: ended_by_operator, expired, stamp_rotated or signed_in_elsewhere
	// (impersonation.EndReason). Optional and additive.
	EndReason     string    `json:"end_reason,omitzero"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (ImpersonationEndedV1) Topic() string { return "identity.impersonation_ended.v1" }

// OccurredAt returns the domain timestamp.
func (e ImpersonationEndedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// Compile-time assertions + registration.
var (
	_ Platform = ImpersonationStartedV1{}
	_ Platform = ImpersonationEndedV1{}

	_ = register(ImpersonationStartedV1{})
	_ = register(ImpersonationEndedV1{})
)
