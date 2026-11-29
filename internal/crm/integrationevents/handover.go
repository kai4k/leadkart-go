package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// CrmLeadsHandedOverV1 — the CRM finished moving a leaver's leads (ADR 0077). It answers
// identity.membership_deactivated.v1 for a deactivation that carried a handover plan, and is
// emitted by the handler itself, not by an aggregate. Identity stores it as the "leads" result of
// the handover.
//
// Chosen is how the receiver was decided: manager | member | auto, or fallback when the named
// receiver could not take the work and it stayed with the team lead's custody. Remaining is how
// many leads the member still holds.
//
// Wire alias: `crm.leads_handed_over.v1`. Tenant-scoped.
type CrmLeadsHandedOverV1 struct {
	HandoverID         uuid.UUID `json:"handover_id"`
	TenantIDClaim      uuid.UUID `json:"tenant_id"`
	FromMembershipID   uuid.UUID `json:"from_membership_id"`
	TargetMembershipID uuid.UUID `json:"target_membership_id,omitzero"`
	Chosen             string    `json:"chosen"`
	Assigned           int       `json:"assigned"`
	Remaining          int       `json:"remaining"`
	OccurredAtUTC      time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (CrmLeadsHandedOverV1) Topic() string { return "crm.leads_handed_over.v1" }

// OccurredAt returns the domain timestamp.
func (e CrmLeadsHandedOverV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e CrmLeadsHandedOverV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = CrmLeadsHandedOverV1{}

	_ = register(CrmLeadsHandedOverV1{})
)
