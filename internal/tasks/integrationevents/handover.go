package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// WorkItemsHandedOverV1 — Tasks finished moving a leaver's open tasks (ADR 0077). It answers
// identity.membership_deactivated.v1 for a deactivation that carried a handover plan, and is
// emitted by the handler itself, not by an aggregate. Identity stores it as the "tasks" result of
// the handover. Tasks linked to a lead follow the lead (crm.lead_assigned.v1) and are not counted.
//
// Chosen is how the receiver was decided: manager | member | auto, or fallback when the named
// receiver could not take the work and it stayed where it was. Remaining is how many open tasks
// the member still holds.
//
// Wire alias: `tasks.work_items_handed_over.v1`. Tenant-scoped.
type WorkItemsHandedOverV1 struct {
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
func (WorkItemsHandedOverV1) Topic() string { return "tasks.work_items_handed_over.v1" }

// OccurredAt returns the domain timestamp.
func (e WorkItemsHandedOverV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e WorkItemsHandedOverV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = WorkItemsHandedOverV1{}

	_ = register(WorkItemsHandedOverV1{})
)
