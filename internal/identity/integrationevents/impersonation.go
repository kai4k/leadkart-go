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

// ImpersonationEndedV1 — the operator ended their impersonation session (ADR 0045): the session, the
// operator, the company, the reason it was opened for, and the operator's Super Admin flag. Written in
// the end command's own transaction: no event, the session stays open (ADR 0087 decision 4). A
// session that simply expires has no end event; its start event names its expiry.
type ImpersonationEndedV1 struct {
	platformMarker

	SessionID           uuid.UUID `json:"session_id"`
	OperatorPersonID    uuid.UUID `json:"operator_person_id"`
	TargetTenantID      uuid.UUID `json:"target_tenant_id"`
	Reason              string    `json:"reason"`
	OperatorIsSuperUser bool      `json:"operator_is_super_user"`
	OccurredAtUTC       time.Time `json:"occurred_at_utc"`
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
