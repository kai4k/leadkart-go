package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// MemberHandoverCompletedV1 — the CRM and Tasks have both reported on a leaver's handover (ADR 0077).
// It is emitted by identity itself, once per handover, when the second result is stored, and carries
// everything the digests need so Notifications reads nothing of identity: who left and who decided,
// the team lead, the reports that moved and their new manager, how many permission requests waited on
// the leaver (now with the team lead), and what each kind of work did.
//
// MemberName is the leaver's display name at the time. RequestedBy is nil when platform staff made
// the deactivation. Wire alias: `identity.member_handover_completed.v1`. Tenant-scoped.
type MemberHandoverCompletedV1 struct {
	HandoverID       uuid.UUID            `json:"handover_id"`
	TenantIDClaim    uuid.UUID            `json:"tenant_id"`
	MembershipID     uuid.UUID            `json:"membership_id"`
	MemberName       string               `json:"member_name"`
	RequestedBy      uuid.UUID            `json:"requested_by,omitzero"`
	LeadMembershipID uuid.UUID            `json:"lead_membership_id,omitzero"`
	ReportsTo        uuid.UUID            `json:"reports_to,omitzero"`
	MovedReports     []uuid.UUID          `json:"moved_reports,omitzero"`
	RequestsWaiting  int                  `json:"requests_waiting"`
	Work             []MemberHandoverWork `json:"work"`
	OccurredAtUTC    time.Time            `json:"occurred_at_utc"`
}

// MemberHandoverWork is one kind of work (leads or tasks) in [MemberHandoverCompletedV1] (a field, not
// an event): where it went (nil when it stayed with the team lead's custody), how the receiver was
// chosen, how many records moved and how many stayed.
type MemberHandoverWork struct {
	Kind               string    `json:"kind"`
	TargetMembershipID uuid.UUID `json:"target_membership_id,omitzero"`
	Chosen             string    `json:"chosen"`
	Assigned           int       `json:"assigned"`
	Remaining          int       `json:"remaining"`
}

// Topic returns the canonical wire alias.
func (MemberHandoverCompletedV1) Topic() string { return "identity.member_handover_completed.v1" }

// OccurredAt returns the domain timestamp.
func (e MemberHandoverCompletedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e MemberHandoverCompletedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = MemberHandoverCompletedV1{}

	_ = register(MemberHandoverCompletedV1{})
)
