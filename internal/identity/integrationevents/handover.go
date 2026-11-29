package integrationevents

import (
	"slices"
	"time"

	"github.com/google/uuid"
)

// MemberHandoverCompletedV1 — the CRM and Tasks have both reported on a leaver's handover (ADR 0077).
// It is emitted by identity itself, once per handover, when the second result is stored, and carries
// everything the digests need so Notifications reads nothing of identity: who left and who decided,
// the team lead, the reports that moved and their new manager, how many permission requests waited on
// the leaver (RequestsWaiting) and how many of them went with the moved reports to their new manager
// (RequestsToNewManager; the rest now wait on the team lead, the next active manager up), and what each
// kind of work did.
//
// MemberName is the leaver's display name at the time. RequestedBy is nil when platform staff made
// the deactivation. Wire alias: `identity.member_handover_completed.v1`. Tenant-scoped.
type MemberHandoverCompletedV1 struct {
	HandoverID       uuid.UUID   `json:"handover_id"`
	TenantIDClaim    uuid.UUID   `json:"tenant_id"`
	MembershipID     uuid.UUID   `json:"membership_id"`
	MemberName       string      `json:"member_name"`
	RequestedBy      uuid.UUID   `json:"requested_by,omitzero"`
	LeadMembershipID uuid.UUID   `json:"lead_membership_id,omitzero"`
	ReportsTo        uuid.UUID   `json:"reports_to,omitzero"`
	MovedReports     []uuid.UUID `json:"moved_reports,omitzero"`
	RequestsWaiting  int         `json:"requests_waiting"`
	// RequestsToNewManager are those of RequestsWaiting that now wait on ReportsTo (LVR-I8).
	RequestsToNewManager int                  `json:"requests_to_new_manager"`
	Work                 []MemberHandoverWork `json:"work"`
	OccurredAtUTC        time.Time            `json:"occurred_at_utc"`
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

// MemberHandoverRequestedV1 — an admin retried a leaver's hand-over that needed attention (a kind of
// work had not reported within its bound, ADR 0077, LVR-I4): it re-sends the plan the deactivation
// stored to the kinds that never reported (Kinds). The modules run it as they ran the deactivation's
// plan (replay-safe: what already moved is not moved again, and the counts are the batch's). RetriedBy
// is the admin (nil when platform staff retried). Wire alias: `identity.member_handover_requested.v1`.
type MemberHandoverRequestedV1 struct {
	HandoverID    uuid.UUID          `json:"handover_id"`
	TenantIDClaim uuid.UUID          `json:"tenant_id"`
	MembershipID  uuid.UUID          `json:"membership_id"`
	Kinds         []string           `json:"kinds"`
	Plan          MemberHandoverPlan `json:"plan"`
	RetriedBy     uuid.UUID          `json:"retried_by,omitzero"`
	OccurredAtUTC time.Time          `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (MemberHandoverRequestedV1) Topic() string { return "identity.member_handover_requested.v1" }

// OccurredAt returns the domain timestamp.
func (e MemberHandoverRequestedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e MemberHandoverRequestedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// Wants reports whether the retry asks the module that owns kind to run again.
func (e MemberHandoverRequestedV1) Wants(kind string) bool { return slices.Contains(e.Kinds, kind) }

var (
	_ TenantScoped = MemberHandoverCompletedV1{}
	_ TenantScoped = MemberHandoverRequestedV1{}

	_ = register(MemberHandoverCompletedV1{})
	_ = register(MemberHandoverRequestedV1{})
)
