package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// CrmLeadAssignedV1 — a CrmLead's current assignee changed (first
// assignment or reassignment). AssignmentHistory row written in the
// same transaction by the command handler.
//
// Wire alias: `crm.lead_assigned.v1`.
type CrmLeadAssignedV1 struct {
	LeadID                 uuid.UUID `json:"lead_id"`
	TenantIDClaim          uuid.UUID `json:"tenant_id"`
	PreviousAssignee       uuid.UUID `json:"previous_assignee,omitzero"` // zero on first assignment
	AssigneeMembershipID   uuid.UUID `json:"assignee_membership_id"`
	AssignedByMembershipID uuid.UUID `json:"assigned_by_membership_id,omitzero"` // zero when platform staff made the move
	// ActOperatorID is the platform person behind a move made by platform staff (a handover started by
	// staff, ADR 0077), who is no member of the company; zero for a member. Consumers that stamp the
	// moves they make with the lead (the Tasks move) carry it on.
	ActOperatorID uuid.UUID `json:"act_operator_id,omitzero"`
	Reason        string    `json:"reason,omitzero"` // the actor's reason; consumers that move work with the lead record it
	// AssignmentVersion is the lead's fencing token: +1 on every real assignment, under the lead's
	// row lock. Consumers order a lead's assignments by it, never by OccurredAtUTC (two API servers'
	// clocks can disagree by more than the gap between two reassignments).
	AssignmentVersion int64 `json:"assignment_version,omitzero"`
	// BatchID is the bulk call that made the assignment (a leaver's handover id for a handover); zero
	// for a single assignment. Consumers that notify use it to send one notice per batch.
	BatchID uuid.UUID `json:"batch_id,omitzero"`
	// Handover says the batch was a leaver's hand-over (BatchID is its id, ADR 0077): its receiver is told
	// by the hand-over's own digest, with counts, not by a batch notice (LVR-M9).
	Handover      bool      `json:"handover,omitzero"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (CrmLeadAssignedV1) Topic() string { return "crm.lead_assigned.v1" }

// OccurredAt returns the domain timestamp.
func (e CrmLeadAssignedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e CrmLeadAssignedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// CrmLeadStageChangedV1 — the lead's pipeline stage advanced via the
// state machine. Convert / Lose are emitted as CrmLeadConvertedV1 /
// CrmLeadLostV1; this event covers only the New→Contacted→…→Negotiation
// chain.
//
// Wire alias: `crm.lead_stage_changed.v1`.
type CrmLeadStageChangedV1 struct {
	LeadID                uuid.UUID `json:"lead_id"`
	TenantIDClaim         uuid.UUID `json:"tenant_id"`
	OldStage              string    `json:"old_stage"`
	NewStage              string    `json:"new_stage"`
	ChangedByMembershipID uuid.UUID `json:"changed_by_membership_id"`
	Reason                string    `json:"reason,omitzero"`
	// BatchID is the bulk call that changed the stage; zero for a single change.
	BatchID       uuid.UUID `json:"batch_id,omitzero"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (CrmLeadStageChangedV1) Topic() string { return "crm.lead_stage_changed.v1" }

// OccurredAt returns the domain timestamp.
func (e CrmLeadStageChangedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e CrmLeadStageChangedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// CrmLeadTemperatureChangedV1 — the lead's qualitative interest signal
// changed. Independent of [CrmLeadStageChangedV1].
//
// Wire alias: `crm.lead_temperature_changed.v1`.
type CrmLeadTemperatureChangedV1 struct {
	LeadID                uuid.UUID `json:"lead_id"`
	TenantIDClaim         uuid.UUID `json:"tenant_id"`
	OldTemperature        string    `json:"old_temperature"`
	NewTemperature        string    `json:"new_temperature"`
	ChangedByMembershipID uuid.UUID `json:"changed_by_membership_id"`
	// BatchID is the bulk call that changed the temperature; zero for a single change.
	BatchID       uuid.UUID `json:"batch_id,omitzero"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (CrmLeadTemperatureChangedV1) Topic() string { return "crm.lead_temperature_changed.v1" }

// OccurredAt returns the domain timestamp.
func (e CrmLeadTemperatureChangedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e CrmLeadTemperatureChangedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// CrmCallLoggedV1 — a CallLog was created against a lead. Wire alias:
// `crm.call_logged.v1`. Append-only — no subsequent update / delete events.
//
// CallbackWindowStartAt + CallbackWindowEndAt are populated when the
// caller stamped a callback window per BRD §4.5. Both zero when no
// callback was requested. The CRM Reminder slice's CallLogged
// subscriber consumes Start to mint a callback reminder due at that
// time; when both are zero the subscriber short-circuits.
//
// Note: extending an existing V1 event with *additive, omitzero* fields
// is wire-stable per messaging.md "Event versioning" — old consumers
// ignore the new fields, new consumers tolerate their absence on old
// events. A breaking shape change would require a V2 alias.
type CrmCallLoggedV1 struct {
	CallID                uuid.UUID `json:"call_id"`
	LeadID                uuid.UUID `json:"lead_id"`
	TenantIDClaim         uuid.UUID `json:"tenant_id"`
	Outcome               string    `json:"outcome"`
	Connected             bool      `json:"connected,omitzero"`
	LoggedByMembershipID  uuid.UUID `json:"logged_by_membership_id"`
	CallbackWindowStartAt time.Time `json:"callback_window_start_at,omitzero"`
	CallbackWindowEndAt   time.Time `json:"callback_window_end_at,omitzero"`
	OccurredAtUTC         time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (CrmCallLoggedV1) Topic() string { return "crm.call_logged.v1" }

// OccurredAt returns the domain timestamp.
func (e CrmCallLoggedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e CrmCallLoggedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// CrmLeadConvertedV1 — terminal-success transition. The future Orders
// module consumes this as the trigger to seed a Quotation skeleton per
// ADR 0060 contract for the v0.4+ Orders work.
//
// Wire alias: `crm.lead_converted.v1`.
type CrmLeadConvertedV1 struct {
	LeadID                  uuid.UUID `json:"lead_id"`
	TenantIDClaim           uuid.UUID `json:"tenant_id"`
	ConvertedByMembershipID uuid.UUID `json:"converted_by_membership_id"`
	// BatchID is the bulk call that converted the lead; zero for a single conversion.
	BatchID       uuid.UUID `json:"batch_id,omitzero"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (CrmLeadConvertedV1) Topic() string { return "crm.lead_converted.v1" }

// OccurredAt returns the domain timestamp.
func (e CrmLeadConvertedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e CrmLeadConvertedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// CrmLeadLostV1 — terminal-failure transition. Carries the audit
// reason required at [crmlead.CrmLead.Lose].
//
// Wire alias: `crm.lead_lost.v1`.
type CrmLeadLostV1 struct {
	LeadID             uuid.UUID `json:"lead_id"`
	TenantIDClaim      uuid.UUID `json:"tenant_id"`
	LostByMembershipID uuid.UUID `json:"lost_by_membership_id"`
	Reason             string    `json:"reason"`
	LostReasonCode     string    `json:"lost_reason_code,omitzero"`
	// BatchID is the bulk call that lost the lead; zero for a single loss.
	BatchID       uuid.UUID `json:"batch_id,omitzero"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (CrmLeadLostV1) Topic() string { return "crm.lead_lost.v1" }

// OccurredAt returns the domain timestamp.
func (e CrmLeadLostV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e CrmLeadLostV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// CrmLeadReopenedV1 — a lost lead was brought back.
//
// Wire alias: `crm.lead_reopened.v1`.
type CrmLeadReopenedV1 struct {
	LeadID        uuid.UUID `json:"lead_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	FromStage     string    `json:"from_stage"`
	ToStage       string    `json:"to_stage"`
	By            uuid.UUID `json:"by"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (CrmLeadReopenedV1) Topic() string { return "crm.lead_reopened.v1" }

// OccurredAt returns the domain timestamp.
func (e CrmLeadReopenedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e CrmLeadReopenedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// Compile-time assertions: each CRM event satisfies TenantScoped +
// Event. Build fails if a future field-rename or method drop breaks
// the contract.
var (
	_ TenantScoped = CrmLeadAssignedV1{}
	_ TenantScoped = CrmLeadStageChangedV1{}
	_ TenantScoped = CrmLeadTemperatureChangedV1{}
	_ TenantScoped = CrmCallLoggedV1{}
	_ TenantScoped = CrmLeadConvertedV1{}
	_ TenantScoped = CrmLeadLostV1{}
	_ TenantScoped = CrmLeadReopenedV1{}

	_ = register(CrmLeadAssignedV1{})
	_ = register(CrmLeadStageChangedV1{})
	_ = register(CrmLeadTemperatureChangedV1{})
	_ = register(CrmCallLoggedV1{})
	_ = register(CrmLeadConvertedV1{})
	_ = register(CrmLeadLostV1{})
	_ = register(CrmLeadReopenedV1{})
)

// CrmLeadsMergedV1 — a duplicate lead was merged into another; the loser is kept, marked merged.
//
// Wire alias: `crm.leads_merged.v1`.
type CrmLeadsMergedV1 struct {
	WinnerID             uuid.UUID `json:"winner_id"`
	LoserID              uuid.UUID `json:"loser_id"`
	TenantIDClaim        uuid.UUID `json:"tenant_id"`
	MergedByMembershipID uuid.UUID `json:"by"`
	OccurredAtUTC        time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (CrmLeadsMergedV1) Topic() string { return "crm.leads_merged.v1" }

// OccurredAt returns the domain timestamp.
func (e CrmLeadsMergedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e CrmLeadsMergedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = CrmLeadsMergedV1{}
	_              = register(CrmLeadsMergedV1{})
)

// CrmLeadConversionUndoRequestedV1 — a member asked to undo a conversion; Orders answers with a close or a refusal.
//
// Wire alias: `crm.lead_conversion_undo_requested.v1`.
type CrmLeadConversionUndoRequestedV1 struct {
	LeadID                  uuid.UUID `json:"lead_id"`
	TenantIDClaim           uuid.UUID `json:"tenant_id"`
	RequestedByMembershipID uuid.UUID `json:"by"`
	OccurredAtUTC           time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (CrmLeadConversionUndoRequestedV1) Topic() string {
	return "crm.lead_conversion_undo_requested.v1"
}

// OccurredAt returns the domain timestamp.
func (e CrmLeadConversionUndoRequestedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e CrmLeadConversionUndoRequestedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = CrmLeadConversionUndoRequestedV1{}
	_              = register(CrmLeadConversionUndoRequestedV1{})
)

// CrmLeadConversionUndoneV1 — the conversion was undone: the lead is back in its earlier stage.
//
// Wire alias: `crm.lead_conversion_undone.v1`.
type CrmLeadConversionUndoneV1 struct {
	LeadID               uuid.UUID `json:"lead_id"`
	TenantIDClaim        uuid.UUID `json:"tenant_id"`
	ToStage              string    `json:"to_stage"`
	UndoneByMembershipID uuid.UUID `json:"by"`
	OccurredAtUTC        time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (CrmLeadConversionUndoneV1) Topic() string { return "crm.lead_conversion_undone.v1" }

// OccurredAt returns the domain timestamp.
func (e CrmLeadConversionUndoneV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e CrmLeadConversionUndoneV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = CrmLeadConversionUndoneV1{}
	_              = register(CrmLeadConversionUndoneV1{})
)

// LeadLicence is one licence in [CrmLeadLicencesChangedV1]; a date is YYYY-MM-DD, empty when not known.
type LeadLicence struct {
	Number    string   `json:"number"`
	Forms     []string `json:"forms"`
	ValidFrom string   `json:"valid_from,omitzero"`
	ValidTo   string   `json:"valid_to,omitzero"`
	Active    bool     `json:"active"`
}

// CrmLeadLicencesChangedV1 — a lead's drug licences changed; the event carries the whole set, so the newest one wins.
//
// Wire alias: `crm.lead_licences_changed.v1`.
type CrmLeadLicencesChangedV1 struct {
	LeadID        uuid.UUID     `json:"lead_id"`
	TenantIDClaim uuid.UUID     `json:"tenant_id"`
	Licences      []LeadLicence `json:"licences"`
	OccurredAtUTC time.Time     `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (CrmLeadLicencesChangedV1) Topic() string { return "crm.lead_licences_changed.v1" }

// OccurredAt returns the domain timestamp.
func (e CrmLeadLicencesChangedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e CrmLeadLicencesChangedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = CrmLeadLicencesChangedV1{}
	_              = register(CrmLeadLicencesChangedV1{})
)
