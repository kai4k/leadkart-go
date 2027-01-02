package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// CrmReminderCreatedV1 — a Reminder was minted in a tenant. The Type
// field carries the source classification (`callback`, `mature_lead`,
// `manual`) so downstream consumers can route per source.
//
// Wire alias: `crm.reminder_created.v1`. Tenant-scoped.
type CrmReminderCreatedV1 struct {
	ReminderID             uuid.UUID `json:"reminder_id"`
	TenantIDClaim          uuid.UUID `json:"tenant_id"`
	LeadID                 uuid.UUID `json:"lead_id"`
	AssignedToMembershipID uuid.UUID `json:"assigned_to_membership_id"`
	Type                   string    `json:"type"`
	DueAtUTC               time.Time `json:"due_at_utc"`
	SourceCallLogID        uuid.UUID `json:"source_call_log_id,omitzero"`
	CreatedByMembershipID  uuid.UUID `json:"created_by_membership_id,omitzero"`
	// BatchID is the bulk call that created the reminder; zero for a single one.
	BatchID       uuid.UUID `json:"batch_id,omitzero"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (CrmReminderCreatedV1) Topic() string { return "crm.reminder_created.v1" }

// OccurredAt returns the domain timestamp.
func (e CrmReminderCreatedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e CrmReminderCreatedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// CrmReminderMarkedSentV1 — a pending reminder was marked as sent
// (user explicitly fired the reminder action).
//
// Wire alias: `crm.reminder_marked_sent.v1`.
type CrmReminderMarkedSentV1 struct {
	ReminderID           uuid.UUID `json:"reminder_id"`
	TenantIDClaim        uuid.UUID `json:"tenant_id"`
	LeadID               uuid.UUID `json:"lead_id"`
	MarkedByMembershipID uuid.UUID `json:"marked_by_membership_id"`
	OccurredAtUTC        time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (CrmReminderMarkedSentV1) Topic() string { return "crm.reminder_marked_sent.v1" }

// OccurredAt returns the domain timestamp.
func (e CrmReminderMarkedSentV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e CrmReminderMarkedSentV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// CrmReminderCancelledV1 — a pending reminder was cancelled by a user.
// Reason is REQUIRED (audit doctrine).
//
// Wire alias: `crm.reminder_cancelled.v1`.
type CrmReminderCancelledV1 struct {
	ReminderID              uuid.UUID `json:"reminder_id"`
	TenantIDClaim           uuid.UUID `json:"tenant_id"`
	LeadID                  uuid.UUID `json:"lead_id"`
	CancelledByMembershipID uuid.UUID `json:"cancelled_by_membership_id"`
	Reason                  string    `json:"reason"`
	OccurredAtUTC           time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (CrmReminderCancelledV1) Topic() string { return "crm.reminder_cancelled.v1" }

// OccurredAt returns the domain timestamp.
func (e CrmReminderCancelledV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e CrmReminderCancelledV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// CrmReminderReassignedV1 — a pending reminder followed its lead to the lead's new assignee
// (ADR 0076 W7). The same transaction writes the reminder's assignment-history row.
//
// Wire alias: `crm.reminder_reassigned.v1`.
type CrmReminderReassignedV1 struct {
	ReminderID              uuid.UUID `json:"reminder_id"`
	TenantIDClaim           uuid.UUID `json:"tenant_id"`
	LeadID                  uuid.UUID `json:"lead_id"`
	PreviousAssignee        uuid.UUID `json:"previous_assignee"`
	NewAssigneeMembershipID uuid.UUID `json:"new_assignee_membership_id"`
	// FromLeadID is the lead the reminder came from when a merge moved it to LeadID (zero when it did not move).
	FromLeadID               uuid.UUID `json:"from_lead_id,omitzero"`
	ReassignedByMembershipID uuid.UUID `json:"reassigned_by_membership_id,omitzero"` // zero when platform staff made the move
	ActOperatorID            uuid.UUID `json:"act_operator_id,omitzero"`             // the platform person behind a move made by staff
	Reason                   string    `json:"reason,omitzero"`
	BatchID                  string    `json:"batch_id,omitzero"`
	OccurredAtUTC            time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (CrmReminderReassignedV1) Topic() string { return "crm.reminder_reassigned.v1" }

// OccurredAt returns the domain timestamp.
func (e CrmReminderReassignedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e CrmReminderReassignedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// CrmReminderRescheduledV1 — a pending reminder was moved to a new due time (its due notice re-arms). A change
// of the note alone carries equal from and to times. By is the zero UUID when the system repeats a reminder.
//
// Wire alias: `crm.reminder_rescheduled.v1`.
type CrmReminderRescheduledV1 struct {
	ReminderID    uuid.UUID `json:"reminder_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	LeadID        uuid.UUID `json:"lead_id"`
	FromDueAt     time.Time `json:"from_due_at"`
	ToDueAt       time.Time `json:"to_due_at"`
	By            uuid.UUID `json:"by"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (CrmReminderRescheduledV1) Topic() string { return "crm.reminder_rescheduled.v1" }

// OccurredAt returns the domain timestamp.
func (e CrmReminderRescheduledV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e CrmReminderRescheduledV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// CrmReminderDueV1 — a pending reminder is due (within its notice lead): raised once per reminder per due time (a
// reschedule re-arms it), for Notifications to tell the person to call. Responsible is the stand-in while the assignee
// has left (ADR 0076 L4); zero otherwise. Type is the reminder's kind (callback, mature_lead, manual): the notice names it.
//
// Wire alias: `crm.reminder_due.v1`.
type CrmReminderDueV1 struct {
	ReminderID    uuid.UUID `json:"reminder_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	LeadID        uuid.UUID `json:"lead_id"`
	AssignedTo    uuid.UUID `json:"assigned_to"`
	Responsible   uuid.UUID `json:"responsible,omitzero"`
	Type          string    `json:"type,omitempty"`
	DueAt         time.Time `json:"due_at"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (CrmReminderDueV1) Topic() string { return "crm.reminder_due.v1" }

// OccurredAt returns the domain timestamp.
func (e CrmReminderDueV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e CrmReminderDueV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// Compile-time assertions + registry binding.
var (
	_ TenantScoped = CrmReminderCreatedV1{}
	_ TenantScoped = CrmReminderMarkedSentV1{}
	_ TenantScoped = CrmReminderCancelledV1{}
	_ TenantScoped = CrmReminderReassignedV1{}
	_ TenantScoped = CrmReminderRescheduledV1{}
	_ TenantScoped = CrmReminderDueV1{}

	_ = register(CrmReminderReassignedV1{})
	_ = register(CrmReminderRescheduledV1{})
	_ = register(CrmReminderDueV1{})

	_ = register(CrmReminderCreatedV1{})
	_ = register(CrmReminderMarkedSentV1{})
	_ = register(CrmReminderCancelledV1{})
)
