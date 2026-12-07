package integrationevents

import (
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/handover"
)

// MembershipCreatedV1 — a Person joined a tenant (or rejoined after a
// gap). Consumed by Tasks/CRM/etc. for default permission-set seeding
// + future hierarchy initialisation.
type MembershipCreatedV1 struct {
	MembershipID  uuid.UUID `json:"membership_id"`
	PersonID      uuid.UUID `json:"person_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (MembershipCreatedV1) Topic() string { return "identity.membership_created.v1" }

// OccurredAt returns the domain timestamp.
func (e MembershipCreatedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped]. Method form (not direct field
// read) keeps the marker interface consistent across types — some
// future events may compute the tenant from a richer field set.
func (e MembershipCreatedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// MembershipLeftV1 — a member left the company: Active or Inactive → Left (ADR 0079; job change,
// resignation). Consumed by CRM (hand over leads, reminder custody), Tasks (hand over open work
// items) and identity (end that company's refresh families).
type MembershipLeftV1 struct {
	MembershipID  uuid.UUID `json:"membership_id"`
	PersonID      uuid.UUID `json:"person_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	Reason        string    `json:"reason"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`

	// Handover is the plan for the leaver's work (ADR 0077); nil when the departure carried none.
	Handover *MemberHandoverPlan `json:"handover,omitzero"`
}

// MemberHandoverPlan is the plan a departure carries for the leaver's work (a field of
// [MembershipLeftV1], not an event). To is manager | member | auto; TargetMembershipID is
// the receiver for manager and member and the fallback for auto; the candidate lists are the
// teammates auto picks the lightest-loaded from, per kind of work (those who hold the permission
// to work it).
type MemberHandoverPlan struct {
	HandoverID  uuid.UUID `json:"handover_id"`
	RequestedBy uuid.UUID `json:"requested_by,omitzero"`
	// OperatorPersonID is the platform person who deactivated, set instead of RequestedBy when platform
	// staff (no member of the company) made the deactivation: the moves are stamped with it.
	OperatorPersonID uuid.UUID `json:"operator_person_id,omitzero"`
	To               string    `json:"to"`
	// TargetMembershipID is absent when nobody may take the work (the work then stays where it is).
	TargetMembershipID uuid.UUID `json:"target_membership_id,omitzero"`
	// ManagerMembershipID is "the team lead" for the work: the nearest member up the leaver's chain
	// (else a Company Owner) who may take every kind of it; the next receiver after a named member who
	// can no longer take it. Absent when nobody may.
	ManagerMembershipID uuid.UUID `json:"manager_membership_id,omitzero"`
	// Reason is what every moved record's history row carries ("Left the company: …"), built once by
	// identity and already cut to the smallest column it lands in: the modules write it as given.
	Reason         string      `json:"reason"`
	LeadCandidates []uuid.UUID `json:"lead_candidates,omitzero"`
	TaskCandidates []uuid.UUID `json:"task_candidates,omitzero"`
	// LeadReach and TaskReach are the deactivating caller's write scope for each kind (ADR 0076 W5):
	// the modules re-check every receiver against it when the work moves.
	LeadReach HandoverReach `json:"lead_reach"`
	TaskReach HandoverReach `json:"task_reach"`
}

// HandoverReach is a caller's write scope for one kind of work (a field, not an event): the whole
// company, their team (the caller's own subtree), or, with neither, only the caller.
type HandoverReach struct {
	All  bool `json:"all"`
	Team bool `json:"team"`
}

// ForKind is the plan as the module that owns kind (common/handover KindLeads, KindTasks) runs it, with
// the caller's reach for that kind: the one mapping every module's subscriber uses (LVR-I11).
func (p MemberHandoverPlan) ForKind(leaver uuid.UUID, kind string) (handover.Plan, HandoverReach) {
	str := func(id uuid.UUID) string {
		if id == uuid.Nil {
			return ""
		}
		return id.String()
	}
	cands, reach := p.LeadCandidates, p.LeadReach
	if kind == handover.KindTasks {
		cands, reach = p.TaskCandidates, p.TaskReach
	}
	out := handover.Plan{
		ID: str(p.HandoverID), From: str(leaver), To: p.To, Target: str(p.TargetMembershipID), Manager: str(p.ManagerMembershipID),
		RequestedBy: str(p.RequestedBy), OperatorPersonID: str(p.OperatorPersonID), Reason: p.Reason,
		Candidates: make([]string, 0, len(cands)),
	}
	for _, c := range cands {
		out.Candidates = append(out.Candidates, c.String())
	}
	return out, reach
}

// Topic returns the canonical wire alias.
func (MembershipLeftV1) Topic() string { return "identity.membership_left.v1" }

// OccurredAt returns the domain timestamp.
func (e MembershipLeftV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e MembershipLeftV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// MembershipSwitchedOffV1 — Active → Inactive (ADR 0079): the member is still with the company
// and keeps their work, but cannot sign in. Consumed by identity (end that company's refresh
// families).
type MembershipSwitchedOffV1 struct {
	MembershipID  uuid.UUID `json:"membership_id"`
	PersonID      uuid.UUID `json:"person_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	Reason        string    `json:"reason"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (MembershipSwitchedOffV1) Topic() string { return "identity.membership_switched_off.v1" }

// OccurredAt returns the domain timestamp.
func (e MembershipSwitchedOffV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e MembershipSwitchedOffV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// MembershipActivatedV1 — Inactive → Active (ADR 0079). Reason is empty when none was given.
type MembershipActivatedV1 struct {
	MembershipID  uuid.UUID `json:"membership_id"`
	PersonID      uuid.UUID `json:"person_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	Reason        string    `json:"reason"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (MembershipActivatedV1) Topic() string { return "identity.membership_activated.v1" }

// OccurredAt returns the domain timestamp.
func (e MembershipActivatedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e MembershipActivatedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// MembershipReactivatedV1 — Left → Active (e.g. re-hire). Consumers
// re-enable per-user channels closed by [MembershipLeftV1].
type MembershipReactivatedV1 struct {
	MembershipID  uuid.UUID `json:"membership_id"`
	PersonID      uuid.UUID `json:"person_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (MembershipReactivatedV1) Topic() string { return "identity.membership_reactivated.v1" }

// OccurredAt returns the domain timestamp.
func (e MembershipReactivatedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e MembershipReactivatedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// MembershipRoleAssignedV1 — a Role was assigned to a Membership.
// Drives SecurityStamp rotation per security.md "SecurityStamp rotation
// triggers" + permission-cache invalidation downstream.
type MembershipRoleAssignedV1 struct {
	MembershipID  uuid.UUID `json:"membership_id"`
	PersonID      uuid.UUID `json:"person_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	RoleID        uuid.UUID `json:"role_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (MembershipRoleAssignedV1) Topic() string { return "identity.membership_role_assigned.v1" }

// OccurredAt returns the domain timestamp.
func (e MembershipRoleAssignedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e MembershipRoleAssignedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// MembershipRoleRevokedV1 — a Role was removed from a Membership.
type MembershipRoleRevokedV1 struct {
	MembershipID  uuid.UUID `json:"membership_id"`
	PersonID      uuid.UUID `json:"person_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	RoleID        uuid.UUID `json:"role_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (MembershipRoleRevokedV1) Topic() string { return "identity.membership_role_revoked.v1" }

// OccurredAt returns the domain timestamp.
func (e MembershipRoleRevokedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e MembershipRoleRevokedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// MembershipPermissionsUpdatedV1 — the per-Membership permission overlay
// (granted / revoked override slices) changed. Single event per mutation
// regardless of granularity — consumers re-resolve effective permissions
// rather than diff per-permission deltas.
type MembershipPermissionsUpdatedV1 struct {
	MembershipID  uuid.UUID `json:"membership_id"`
	PersonID      uuid.UUID `json:"person_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (MembershipPermissionsUpdatedV1) Topic() string {
	return "identity.membership_permissions_updated.v1"
}

// OccurredAt returns the domain timestamp.
func (e MembershipPermissionsUpdatedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e MembershipPermissionsUpdatedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// MembershipProfileUpdatedV1 — Designation / Department /
// StatusMessage changed. Bundle update so wire payload reads coherently
// without per-field deltas.
type MembershipProfileUpdatedV1 struct {
	MembershipID  uuid.UUID `json:"membership_id"`
	PersonID      uuid.UUID `json:"person_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	Designation   string    `json:"designation"`
	Department    string    `json:"department"`
	StatusMessage string    `json:"status_message"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (MembershipProfileUpdatedV1) Topic() string { return "identity.membership_profile_updated.v1" }

// OccurredAt returns the domain timestamp.
func (e MembershipProfileUpdatedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e MembershipProfileUpdatedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// MembershipManagerAssignedV1 — ReportsTo set to a non-zero manager.
// PreviousManager carried for audit narrative + hierarchy-cache
// invalidation. Zero PreviousManager indicates promotion from top-of-tree.
type MembershipManagerAssignedV1 struct {
	MembershipID    uuid.UUID `json:"membership_id"`
	PersonID        uuid.UUID `json:"person_id"`
	TenantIDClaim   uuid.UUID `json:"tenant_id"`
	ManagerID       uuid.UUID `json:"manager_id"`
	PreviousManager uuid.UUID `json:"previous_manager,omitzero"`
	OccurredAtUTC   time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (MembershipManagerAssignedV1) Topic() string {
	return "identity.membership_manager_assigned.v1"
}

// OccurredAt returns the domain timestamp.
func (e MembershipManagerAssignedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e MembershipManagerAssignedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// MembershipManagerRemovedV1 — ReportsTo cleared (top-of-tree). Carries
// PreviousManager so audit subscribers render the diff.
type MembershipManagerRemovedV1 struct {
	MembershipID    uuid.UUID `json:"membership_id"`
	PersonID        uuid.UUID `json:"person_id"`
	TenantIDClaim   uuid.UUID `json:"tenant_id"`
	PreviousManager uuid.UUID `json:"previous_manager"`
	OccurredAtUTC   time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (MembershipManagerRemovedV1) Topic() string {
	return "identity.membership_manager_removed.v1"
}

// OccurredAt returns the domain timestamp.
func (e MembershipManagerRemovedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e MembershipManagerRemovedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// Compile-time assertions + registration.
var (
	_ TenantScoped = MembershipCreatedV1{}
	_ TenantScoped = MembershipLeftV1{}
	_ TenantScoped = MembershipSwitchedOffV1{}
	_ TenantScoped = MembershipActivatedV1{}
	_ TenantScoped = MembershipReactivatedV1{}
	_ TenantScoped = MembershipRoleAssignedV1{}
	_ TenantScoped = MembershipRoleRevokedV1{}
	_ TenantScoped = MembershipPermissionsUpdatedV1{}
	_ TenantScoped = MembershipProfileUpdatedV1{}
	_ TenantScoped = MembershipManagerAssignedV1{}
	_ TenantScoped = MembershipManagerRemovedV1{}

	_ = register(MembershipCreatedV1{})
	_ = register(MembershipLeftV1{})
	_ = register(MembershipSwitchedOffV1{})
	_ = register(MembershipActivatedV1{})
	_ = register(MembershipReactivatedV1{})
	_ = register(MembershipRoleAssignedV1{})
	_ = register(MembershipRoleRevokedV1{})
	_ = register(MembershipPermissionsUpdatedV1{})
	_ = register(MembershipProfileUpdatedV1{})
	_ = register(MembershipManagerAssignedV1{})
	_ = register(MembershipManagerRemovedV1{})
)
