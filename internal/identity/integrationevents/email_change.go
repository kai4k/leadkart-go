package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// The email-change request events (ADR 0078). Tenant-scoped (the requester's company);
// they carry no address: PersonEmailChangedV1 records the old and new email when an
// approval applies the change. A company decider is DecidedByMembership; LeadKart staff
// are DecidedByPerson.

// EmailChangeRequestedV1 — a member asked for their sign-in email to change. Approver is
// company or platform (who is told: a company administrator who outranks RequesterRank,
// or LeadKart staff).
type EmailChangeRequestedV1 struct {
	RequestID             uuid.UUID `json:"request_id"`
	TenantIDClaim         uuid.UUID `json:"tenant_id"`
	RequesterMembershipID uuid.UUID `json:"requester_membership_id"`
	PersonID              uuid.UUID `json:"person_id"`
	Approver              string    `json:"approver"`
	RequesterRank         int       `json:"requester_rank"`
	OccurredAtUTC         time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (EmailChangeRequestedV1) Topic() string { return "identity.email_change_requested.v1" }

// OccurredAt returns the domain timestamp.
func (e EmailChangeRequestedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e EmailChangeRequestedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// EmailChangeRequestReroutedV1 — a pending company request became LeadKart staff's: its
// requester came to hold a rank only staff decide (a company owner or a super-admin member).
// Staff are told it waits (re-review 2 RR2-M5).
type EmailChangeRequestReroutedV1 struct {
	RequestID             uuid.UUID `json:"request_id"`
	TenantIDClaim         uuid.UUID `json:"tenant_id"`
	RequesterMembershipID uuid.UUID `json:"requester_membership_id"`
	PersonID              uuid.UUID `json:"person_id"`
	OccurredAtUTC         time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (EmailChangeRequestReroutedV1) Topic() string {
	return "identity.email_change_request_rerouted.v1"
}

// OccurredAt returns the domain timestamp.
func (e EmailChangeRequestReroutedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e EmailChangeRequestReroutedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// EmailChangeRequestApprovedV1 — the request was approved; the email changed with it.
type EmailChangeRequestApprovedV1 struct {
	RequestID           uuid.UUID `json:"request_id"`
	TenantIDClaim       uuid.UUID `json:"tenant_id"`
	PersonID            uuid.UUID `json:"person_id"`
	DecidedByMembership uuid.UUID `json:"decided_by_membership_id,omitzero"`
	DecidedByPerson     uuid.UUID `json:"decided_by_person_id,omitzero"`
	OccurredAtUTC       time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (EmailChangeRequestApprovedV1) Topic() string {
	return "identity.email_change_request_approved.v1"
}

// OccurredAt returns the domain timestamp.
func (e EmailChangeRequestApprovedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e EmailChangeRequestApprovedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// EmailChangeRequestDeniedV1 — the request was denied; the requester is told the reason.
type EmailChangeRequestDeniedV1 struct {
	RequestID             uuid.UUID `json:"request_id"`
	TenantIDClaim         uuid.UUID `json:"tenant_id"`
	RequesterMembershipID uuid.UUID `json:"requester_membership_id"`
	PersonID              uuid.UUID `json:"person_id"`
	DecidedByMembership   uuid.UUID `json:"decided_by_membership_id,omitzero"`
	DecidedByPerson       uuid.UUID `json:"decided_by_person_id,omitzero"`
	Reason                string    `json:"reason"`
	OccurredAtUTC         time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (EmailChangeRequestDeniedV1) Topic() string { return "identity.email_change_request_denied.v1" }

// OccurredAt returns the domain timestamp.
func (e EmailChangeRequestDeniedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e EmailChangeRequestDeniedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// EmailChangeRequestCancelledV1 — the request was cancelled: withdrawn, superseded,
// requester_left or email_changed. CancelledBy is the member who caused it (absent for staff).
type EmailChangeRequestCancelledV1 struct {
	RequestID     uuid.UUID `json:"request_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	PersonID      uuid.UUID `json:"person_id"`
	Cause         string    `json:"cause"`
	CancelledBy   uuid.UUID `json:"cancelled_by,omitzero"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (EmailChangeRequestCancelledV1) Topic() string {
	return "identity.email_change_request_cancelled.v1"
}

// OccurredAt returns the domain timestamp.
func (e EmailChangeRequestCancelledV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e EmailChangeRequestCancelledV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// Compile-time assertions and registration.
var (
	_ TenantScoped = EmailChangeRequestedV1{}
	_ TenantScoped = EmailChangeRequestReroutedV1{}
	_ TenantScoped = EmailChangeRequestApprovedV1{}
	_ TenantScoped = EmailChangeRequestDeniedV1{}
	_ TenantScoped = EmailChangeRequestCancelledV1{}

	_ = register(EmailChangeRequestedV1{})
	_ = register(EmailChangeRequestReroutedV1{})
	_ = register(EmailChangeRequestApprovedV1{})
	_ = register(EmailChangeRequestDeniedV1{})
	_ = register(EmailChangeRequestCancelledV1{})
)
