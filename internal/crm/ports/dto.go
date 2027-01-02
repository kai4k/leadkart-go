// Package ports holds the CRM module's inbound HTTP + subscriber
// adapters per ADR 0002 + the TDL hexagonal terminology canon.
//
// HTTP handlers translate request/response shapes into [app.Application]
// command + query calls. Per ADR 0046 the wire shapes here are
// MIRRORED in api/openapi.yaml — adding a route or field requires a
// paired spec update (CI-gated by the route-spec-drift test below).
package ports

import (
	"encoding/json"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/crm/domain/calllog"
)

// ----- Lead read DTOs --------------------------------------------------------

// LeadDto is the wire shape returned by GET /api/v1/crm/leads/{leadId}
// + every item in the GET /api/v1/crm/leads list.
type LeadDto struct {
	ID          string `json:"id"`
	TenantID    string `json:"tenant_id"`
	Stage       string `json:"stage"`
	Temperature string `json:"temperature"`
	// NextStages is the stages the stage route takes for this lead; empty for a closed or negotiating one.
	NextStages  []string `json:"next_stages"`
	ContactName string   `json:"contact_name"`
	// PhoneE164 is null for a customer a workbook import created without a phone (source imported).
	PhoneE164      *string  `json:"phone_e164"`
	City           string   `json:"city,omitzero"`
	District       string   `json:"district,omitzero"`
	StateCode      string   `json:"state_code,omitzero"` // GST state code (GOR-I1)
	State          string   `json:"state,omitzero"`      // its name, from the one list
	Pincode        string   `json:"pincode,omitzero"`
	BusinessType   string   `json:"business_type,omitzero"`
	MedicineSystem string   `json:"medicine_system,omitzero"`
	OrderValue     string   `json:"order_value,omitzero"`
	BuyTimeline    string   `json:"buy_timeline,omitzero"`
	HasDrugLicence bool     `json:"has_drug_licence"`
	HasGst         bool     `json:"has_gst"`
	GstVerified    bool     `json:"gst_verified"`
	ProductRanges  []string `json:"product_ranges,omitzero"`
	DosageForms    []string `json:"dosage_forms,omitzero"`
	// GSTIN, AddressLine1, AddressLine2, DrugLicenceNumbers and ContactPerson are the customer
	// profile a workbook import (or the PATCH) fills; absent when empty.
	GSTIN              string `json:"gstin,omitzero"`
	AddressLine1       string `json:"address_line1,omitzero"`
	AddressLine2       string `json:"address_line2,omitzero"`
	DrugLicenceNumbers string `json:"drug_licence_numbers,omitzero"`
	ContactPerson      string `json:"contact_person,omitzero"`
	// Email and PanNumber are the customer's billing identity; absent when empty.
	Email     string `json:"email,omitzero"`
	PanNumber string `json:"pan_number,omitzero"`
	// Tags are the lead's labels; CustomFields its values of the company's custom fields, by field id.
	Tags                    []string          `json:"tags,omitzero"`
	CustomFields            map[string]string `json:"custom_fields,omitzero"`
	ExtraProfile            map[string]any    `json:"extra_profile,omitzero"`
	AssigneeMembershipID    string            `json:"assignee_membership_id,omitzero"`
	AssignedAt              time.Time         `json:"assigned_at,omitzero"`
	Source                  string            `json:"source"`
	SourcePurchaseID        string            `json:"source_purchase_id,omitzero"`
	SourcePlatformLeadID    string            `json:"source_platform_lead_id,omitzero"`
	ImportID                string            `json:"import_id,omitzero"` // the workbook import (source imported)
	ConvertedAt             time.Time         `json:"converted_at,omitzero"`
	ConvertedByMembershipID string            `json:"converted_by_membership_id,omitzero"`
	LostAt                  time.Time         `json:"lost_at,omitzero"`
	LostByMembershipID      string            `json:"lost_by_membership_id,omitzero"`
	LostReason              string            `json:"lost_reason,omitzero"`
	LostReasonCode          string            `json:"lost_reason_code,omitzero"`
	Channel                 string            `json:"channel,omitzero"`
	Campaign                string            `json:"campaign,omitzero"`
	MergedIntoID            string            `json:"merged_into_id,omitzero"`
	// ConversionUndo is "pending" while an undo waits for Orders; ConversionUndoFailedReason why the last one was refused.
	ConversionUndo             string `json:"conversion_undo,omitzero"`
	ConversionUndoFailedReason string `json:"conversion_undo_failed_reason,omitzero"`
	// ConversionUndoUntil is the last company day (YYYY-MM-DD) the conversion can be undone; absent when it cannot.
	ConversionUndoUntil   string    `json:"conversion_undo_until,omitzero"`
	CreatedAt             time.Time `json:"created_at"`
	CreatedByMembershipID string    `json:"created_by_membership_id,omitzero"`

	// LastContactedAt is the latest call logged on the lead, NextFollowUpAt the earliest due time of its
	// pending reminders; absent = never contacted / none pending.
	LastContactedAt time.Time `json:"last_contacted_at,omitzero"`
	NextFollowUpAt  time.Time `json:"next_follow_up_at,omitzero"`

	ProfileUpdatedAt             time.Time `json:"profile_updated_at,omitzero"`
	ProfileUpdatedByMembershipID string    `json:"profile_updated_by_membership_id,omitzero"`

	// MissingFields is the lead's gaps, each naming what it blocks, at any stage (the actions refuse on
	// them at any stage; always an array). Incomplete is len > 0.
	MissingFields []completeness.Gap `json:"missing_fields"`
	Incomplete    bool               `json:"incomplete"`
}

// ListLeadsResponse is the wire shape returned by GET /api/v1/crm/leads.
// Mirrors the [pagination.Page] shape per ADR 0038.
type ListLeadsResponse struct {
	Items      []LeadDto `json:"items"`
	HasMore    bool      `json:"has_more"`
	NextCursor string    `json:"next_cursor,omitzero"`
	// Sort is the order the page is in, as the request named it (or the default).
	Sort string `json:"sort"`
}

// ----- Mutation requests + responses ----------------------------------------

// CreateLeadRequest is the body for POST /api/v1/crm/leads (LB-3): a lead typed in by hand.
type CreateLeadRequest struct {
	ContactName          string `json:"contact_name"`
	PhoneE164            string `json:"phone_e164"`
	City                 string `json:"city,omitzero"`
	District             string `json:"district,omitzero"`
	StateCode            string `json:"state_code,omitzero"` // a GST state code from the one list
	Pincode              string `json:"pincode"`
	BusinessType         string `json:"business_type,omitzero"`
	MedicineSystem       string `json:"medicine_system,omitzero"`
	AssigneeMembershipID string `json:"assignee_membership_id,omitzero"`
	// The billing block. A GSTIN fills the state and the PAN left empty, and must agree with those sent.
	GSTIN              string `json:"gstin,omitzero"`
	AddressLine1       string `json:"address_line1,omitzero"`
	AddressLine2       string `json:"address_line2,omitzero"`
	DrugLicenceNumbers string `json:"drug_licence_numbers,omitzero"`
	ContactPerson      string `json:"contact_person,omitzero"`
	Email              string `json:"email,omitzero"`
	PanNumber          string `json:"pan_number,omitzero"`
	// Channel is how the lead reached the company (walk_in, phone, whatsapp, website, referral, exhibition,
	// field, other); Campaign a label up to 80 characters.
	Channel  string `json:"channel,omitzero"`
	Campaign string `json:"campaign,omitzero"`
	// Tags are stored trimmed and lower case; CustomFields are keyed by the id of an active custom field.
	Tags         []string          `json:"tags,omitzero"`
	CustomFields map[string]string `json:"custom_fields,omitzero"`
}

// CreateLeadResponse is the 201 body of POST /api/v1/crm/leads.
type CreateLeadResponse struct {
	ID string `json:"id"`
}

// UpdateLeadRequest is the body for PATCH /api/v1/crm/leads/{leadId} (LB-4): any of the contact and
// profile fields; a field that is absent is left as it is. Unknown fields are refused.
type UpdateLeadRequest struct {
	ContactName        *string `json:"contact_name"`
	PhoneE164          *string `json:"phone_e164"`
	City               *string `json:"city"`
	District           *string `json:"district"`
	StateCode          *string `json:"state_code"` // a GST state code from the one list; "" clears it
	Pincode            *string `json:"pincode"`
	BusinessType       *string `json:"business_type"`
	MedicineSystem     *string `json:"medicine_system"`
	GSTIN              *string `json:"gstin"` // 15 characters; "" clears it
	AddressLine1       *string `json:"address_line1"`
	AddressLine2       *string `json:"address_line2"`
	DrugLicenceNumbers *string `json:"drug_licence_numbers"`
	ContactPerson      *string `json:"contact_person"`
	Email              *string `json:"email"`      // "" clears it
	PanNumber          *string `json:"pan_number"` // "" clears it; a GSTIN on the lead fills it again
	Channel            *string `json:"channel"`    // "" clears it
	Campaign           *string `json:"campaign"`   // "" clears it
	// Tags replaces the lead's tags; CustomFields writes the fields it names, "" clearing one.
	Tags         *[]string          `json:"tags"`
	CustomFields *map[string]string `json:"custom_fields"`
}

// AssignLeadRequest is the body for POST /api/v1/crm/leads/{leadId}/assign.
type AssignLeadRequest struct {
	AssigneeMembershipID string `json:"assignee_membership_id"`
	Reason               string `json:"reason,omitzero"`
}

// AssignLeadResponse returns the audit-history row ID + the updated
// assignee mirror.
type AssignLeadResponse struct {
	AssignmentID         string `json:"assignment_id,omitzero"`
	AssigneeMembershipID string `json:"assignee_membership_id"`
}

// ChangeStageRequest is the body for POST /api/v1/crm/leads/{leadId}/stage.
type ChangeStageRequest struct {
	NewStage string `json:"new_stage"`
	Reason   string `json:"reason,omitzero"`
}

// ChangeTemperatureRequest is the body for POST /api/v1/crm/leads/{leadId}/temperature.
type ChangeTemperatureRequest struct {
	NewTemperature string `json:"new_temperature"`
}

// LogCallRequest is the body for POST /api/v1/crm/leads/{leadId}/calls.
type LogCallRequest struct {
	Outcome string `json:"outcome"`
	Notes   string `json:"notes,omitzero"`
	// CallbackWindowStartAt and CallbackWindowEndAt are the window the contact asked to be called back in (RFC 3339):
	// both or neither, the end after the start. A window makes the one callback reminder.
	CallbackWindowStartAt *time.Time `json:"callback_window_start_at,omitzero"`
	CallbackWindowEndAt   *time.Time `json:"callback_window_end_at,omitzero"`
}

// callbackWindow reads the request's window: both or neither, the end after the start; false is an invalid window.
func (r LogCallRequest) callbackWindow() (calllog.CallbackWindow, bool) {
	switch {
	case r.CallbackWindowStartAt == nil && r.CallbackWindowEndAt == nil:
		return calllog.CallbackWindow{}, true
	case r.CallbackWindowStartAt == nil || r.CallbackWindowEndAt == nil,
		r.CallbackWindowStartAt.IsZero() || !r.CallbackWindowEndAt.After(*r.CallbackWindowStartAt):
		return calllog.CallbackWindow{}, false
	}
	return calllog.CallbackWindow{Start: r.CallbackWindowStartAt.UTC(), End: r.CallbackWindowEndAt.UTC()}, true
}

// LogCallResponse returns the new call-log ID.
type LogCallResponse struct {
	CallID string `json:"call_id"`
}

// LoseLeadRequest is the body for POST /api/v1/crm/leads/{leadId}/lose.
type LoseLeadRequest struct {
	ReasonCode string `json:"reason_code"`
	Reason     string `json:"reason"`
}

// BulkAssignLeadsRequest is the body for POST /api/v1/crm/leads/bulk-assign (ADR 0076 L6). Name
// either lead_ids (up to 500) or from_assignee_membership_id (everything that member holds,
// optionally only some stages), or from_batch_id (every lead one handover or earlier bulk call
// moved: the book a leaver left); exactly one of the three.
type BulkAssignLeadsRequest struct {
	ToAssigneeMembershipID   string   `json:"to_assignee_membership_id"`
	Reason                   string   `json:"reason"`
	LeadIDs                  []string `json:"lead_ids,omitzero"`
	FromAssigneeMembershipID string   `json:"from_assignee_membership_id,omitzero"`
	FromBatchID              string   `json:"from_batch_id,omitzero"`
	Stages                   []string `json:"stages,omitzero"`
}

// BulkAssignSkipped is a lead one bulk call did not move.
type BulkAssignSkipped struct {
	LeadID string `json:"lead_id"`
	Code   string `json:"code"`
}

// BulkAssignLeadsResponse is the answer of one bulk call: the batch id its history rows share,
// how many leads moved, the ones skipped, and how many more of the source member's leads match
// (call again while it is above zero).
type BulkAssignLeadsResponse struct {
	BatchID   string              `json:"batch_id"`
	Assigned  int                 `json:"assigned"`
	Skipped   []BulkAssignSkipped `json:"skipped"`
	Remaining int                 `json:"remaining"`
}

// LeadAssignmentDto is one row of GET /api/v1/crm/leads/{leadId}/assignments (ADR 0076 section 5.3).
// Every id is a membership id; resolve names through the member names read, which includes members
// who have left.
type LeadAssignmentDto struct {
	ID               string    `json:"id"`
	LeadID           string    `json:"lead_id"`
	PreviousAssignee string    `json:"previous_assignee_membership_id,omitzero"` // absent on the first assignment
	Assignee         string    `json:"assignee_membership_id"`
	AssignedBy       string    `json:"assigned_by_membership_id,omitzero"` // absent when platform staff made the move
	BySupport        bool      `json:"by_support,omitzero"`                // platform staff made the move; never named (ADR 0077)
	Reason           string    `json:"reason,omitzero"`
	BatchID          string    `json:"batch_id,omitzero"` // set when a bulk transfer wrote the row
	AssignedAt       time.Time `json:"assigned_at"`
}

// ListLeadAssignmentsResponse is the page GET /api/v1/crm/leads/{leadId}/assignments returns.
type ListLeadAssignmentsResponse struct {
	Items      []LeadAssignmentDto `json:"items"`
	HasMore    bool                `json:"has_more"`
	NextCursor string              `json:"next_cursor,omitzero"`
}

// LeadReminderAssignmentDto is one row of GET /api/v1/crm/leads/{leadId}/reminder-assignments (ADR
// 0076 W7): a pending reminder followed its lead from one assignee to the next. Every id is a
// membership id (the reminder id is the reminder's own).
type LeadReminderAssignmentDto struct {
	ID               string    `json:"id"`
	ReminderID       string    `json:"reminder_id"`
	LeadID           string    `json:"lead_id"`
	PreviousAssignee string    `json:"previous_assignee_membership_id"`
	Assignee         string    `json:"assignee_membership_id"`
	AssignedBy       string    `json:"assigned_by_membership_id,omitzero"` // absent when platform staff made the move
	BySupport        bool      `json:"by_support,omitzero"`                // platform staff made the move; never named (ADR 0077)
	Reason           string    `json:"reason,omitzero"`
	BatchID          string    `json:"batch_id,omitzero"`
	AssignedAt       time.Time `json:"assigned_at"`
}

// ListLeadReminderAssignmentsResponse is the page GET /api/v1/crm/leads/{leadId}/reminder-assignments returns.
type ListLeadReminderAssignmentsResponse struct {
	Items      []LeadReminderAssignmentDto `json:"items"`
	HasMore    bool                        `json:"has_more"`
	NextCursor string                      `json:"next_cursor,omitzero"`
}

// LeadCallDto is one row of GET /api/v1/crm/leads/{leadId}/calls (ADR 0076 section 5.3).
type LeadCallDto struct {
	ID                    string    `json:"id"`
	LeadID                string    `json:"lead_id"`
	Outcome               string    `json:"outcome"`
	Notes                 string    `json:"notes,omitzero"`
	LoggedBy              string    `json:"logged_by_membership_id"`
	LoggedAt              time.Time `json:"logged_at"`
	CallbackWindowStartAt time.Time `json:"callback_window_start_at,omitzero"`
	CallbackWindowEndAt   time.Time `json:"callback_window_end_at,omitzero"`
}

// ListLeadCallsResponse is the page GET /api/v1/crm/leads/{leadId}/calls returns.
type ListLeadCallsResponse struct {
	Items      []LeadCallDto `json:"items"`
	HasMore    bool          `json:"has_more"`
	NextCursor string        `json:"next_cursor,omitzero"`
}

// HandoverSummaryResponse is GET /api/v1/crm/leads/handover-summary: what one member holds, within
// the caller's scope, so a manager sees what a leaver leaves behind.
type HandoverSummaryResponse struct {
	AssigneeMembershipID string         `json:"assignee_membership_id"`
	LeadsByStage         map[string]int `json:"leads_by_stage"`
	PendingReminders     int            `json:"pending_reminders"`
}

// ----- Reminder DTOs --------------------------------------------------------

// ReminderDto is the wire shape returned by GET /api/v1/crm/reminders
// items + the reminder mutation endpoints' 200/201 paths.
type ReminderDto struct {
	ID                       string    `json:"id"`
	TenantID                 string    `json:"tenant_id"`
	LeadID                   string    `json:"lead_id"`
	AssignedToMembershipID   string    `json:"assigned_to_membership_id"`
	ResponsibleMembershipID  string    `json:"responsible_membership_id,omitzero"` // the leaver's nearest active manager until the lead is reassigned (ADR 0076 L4)
	CreatedByMembershipID    string    `json:"created_by_membership_id,omitzero"`
	SourceCallLogID          string    `json:"source_call_log_id,omitzero"`
	Type                     string    `json:"type"`
	State                    string    `json:"state"`
	DueAt                    time.Time `json:"due_at"`
	Notes                    string    `json:"notes,omitzero"`
	SentAt                   time.Time `json:"sent_at,omitzero"`
	MarkedSentByMembershipID string    `json:"marked_sent_by_membership_id,omitzero"`
	CancelledAt              time.Time `json:"cancelled_at,omitzero"`
	CancelledByMembershipID  string    `json:"cancelled_by_membership_id,omitzero"`
	CancelReason             string    `json:"cancel_reason,omitzero"`
	CreatedAt                time.Time `json:"created_at"`

	// the lead the reminder belongs to, named by the follow-ups list and by a reschedule
	LeadName      string `json:"lead_name,omitzero"`
	LeadPhoneE164 string `json:"lead_phone_e164,omitzero"`
	LeadCity      string `json:"lead_city,omitzero"`
}

// ListRemindersResponse is the cursor-paginated reminder page shape.
type ListRemindersResponse struct {
	Items      []ReminderDto `json:"items"`
	HasMore    bool          `json:"has_more"`
	NextCursor string        `json:"next_cursor,omitzero"`
	Sort       string        `json:"sort"`
}

// CreateReminderRequest is the body for POST /api/v1/crm/leads/{leadId}/reminders.
//
// `assigned_to_membership_id` is REQUIRED. `due_at` is REQUIRED, an
// RFC 3339 timestamp. `notes` is optional + free-text.
type CreateReminderRequest struct {
	AssignedToMembershipID string    `json:"assigned_to_membership_id"`
	DueAt                  time.Time `json:"due_at"`
	Notes                  string    `json:"notes,omitzero"`
}

// CreateReminderResponse returns the new reminder ID.
type CreateReminderResponse struct {
	ReminderID string `json:"reminder_id"`
}

// CancelReminderRequest is the body for POST /api/v1/crm/reminders/{reminderId}/cancel.
// `reason` is REQUIRED (audit doctrine).
type CancelReminderRequest struct {
	Reason string `json:"reason"`
}

// RescheduleReminderRequest is the body for POST /api/v1/crm/reminders/{reminderId}/reschedule.
//
// `due_at` is REQUIRED, an RFC 3339 timestamp after now. `notes` replaces the note when present; absent keeps it.
type RescheduleReminderRequest struct {
	DueAt time.Time `json:"due_at"`
	Notes *string   `json:"notes,omitzero"`
}

// ----- Error code constants -------------------------------------------------

const (
	errCodeInvalidBody           = "invalid_body"
	errCodeInvalidLeadID         = "invalid_lead_id"
	errCodeInvalidMembershipID   = "invalid_membership_id"
	errCodeInvalidStage          = "invalid_stage"
	errCodeInvalidTemperature    = "invalid_temperature"
	errCodeInvalidOutcome        = "invalid_outcome"
	errCodeInvalidCursor         = "invalid_cursor"
	errCodeLeadNotFound          = "lead_not_found"
	errCodeAssigneeNotEligible   = "assignee_not_eligible"
	errCodeInvalidResponsible    = "invalid_responsible"
	errCodeSearchTooBroad        = "search_too_broad"
	errCodeTooManyLeads          = "too_many_leads"
	errCodeInvalidAssigneeStatus = "invalid_assignee_status"
	errCodeInvalidFilter         = "invalid_filter"
	errCodeMemberNotFound        = "member_not_found"
	errCodeDuplicatePhone        = "duplicate_phone"
	errCodePhoneInvalid          = "phone_invalid"
	errCodePincodeInvalid        = "pincode_invalid"
	errCodeStateCodeInvalid      = "state_code_invalid"
	errCodeContactNameRequired   = "contact_name_required"
	errCodeBusinessTypeInvalid   = "business_type_invalid"
	errCodeMedicineSystemInvalid = "medicine_system_invalid"
	errCodeGSTINInvalid          = "gstin_invalid"
	errCodeInvalidSource         = "invalid_source"
	errCodeInvalidMissingFilter  = "invalid_missing_filter"
	errCodeInvalidSelection      = "invalid_selection"
	errCodeLeadTerminal          = "lead_terminal"
	errCodeReasonRequired        = "reason_required"
	errCodeInvalidReasonCode     = "invalid_reason_code"
	errCodeLeadNotLost           = "lead_not_lost"
	errCodeContactNotFound       = "contact_not_found"
	errCodeTooManyMerged         = "too_many_merged"
	errCodeLeadMerged            = "lead_merged"
	errCodeMergeLoserConverted   = "merge_loser_converted"
	errCodeLeadNotConverted      = "lead_not_converted"
	errCodeConversionTooOld      = "conversion_too_old"
	errCodeConversionUndoPending = "conversion_undo_pending"
	errCodeForbidden             = "forbidden"
	errCodeUnauthenticated       = "unauthenticated"
	errCodeInternalError         = "internal_error"
	errCodeInvalidReminderID     = "invalid_reminder_id"
	errCodeInvalidDueAt          = "invalid_due_at"
	errCodeReminderNotFound      = "reminder_not_found"
	errCodeReminderTerminal      = "reminder_terminal"
	errCodeReminderNotPending    = "reminder_not_pending"
	errCodeDueInPast             = "due_in_past"
	errCodeInvalidCallbackWindow = "invalid_callback_window"
	errCodeWebFormNotFound       = "web_form_not_found"
	errCodeCampaignNotFound      = "campaign_not_found"
	errCodeCampaignClosed        = "campaign_closed"
)

// errorResponse is the wire shape for non-success responses. RFC 9457
// Problem Details fields kept short (the identity-side shape has a
// fuller form; CRM mirrors the minimum subset for slice 1).
type errorResponse struct {
	Type    string              `json:"type,omitzero"`
	Title   string              `json:"title,omitzero"`
	Status  int                 `json:"status,omitzero"`
	Detail  string              `json:"detail,omitzero"`
	Error   string              `json:"error"`
	Message string              `json:"message,omitzero"`
	Errors  map[string][]string `json:"errors,omitzero"`
	// ExistingLeadID names the lead that already holds a phone (409 duplicate_phone), only to a
	// caller whose scope covers that lead.
	ExistingLeadID string `json:"existing_lead_id,omitzero"`
}

// ----- Lead note DTOs -------------------------------------------------------

// AddLeadNoteRequest is the body for POST /api/v1/crm/leads/{leadId}/notes.
type AddLeadNoteRequest struct {
	Body string `json:"body"`
}

// AddLeadNoteResponse names the new note.
type AddLeadNoteResponse struct {
	ID string `json:"id"`
}

// LeadNoteDto is one row of GET /api/v1/crm/leads/{leadId}/notes.
type LeadNoteDto struct {
	ID        string    `json:"id"`
	LeadID    string    `json:"lead_id"`
	Body      string    `json:"body"`
	CreatedBy string    `json:"created_by_membership_id"`
	ByName    string    `json:"by_name,omitzero"`
	CreatedAt time.Time `json:"created_at"`
}

// ListLeadNotesResponse is the page GET /api/v1/crm/leads/{leadId}/notes returns.
type ListLeadNotesResponse struct {
	Items      []LeadNoteDto `json:"items"`
	HasMore    bool          `json:"has_more"`
	NextCursor string        `json:"next_cursor,omitzero"`
}

// LeadHistoryEventDto is one row of GET /api/v1/crm/leads/{leadId}/history, shaped as the company
// audit feed's rows without the person id.
type LeadHistoryEventDto struct {
	ID                string          `json:"id"`
	Action            string          `json:"action"`
	ActorMembershipID string          `json:"actor_membership_id,omitzero"`
	ActorName         string          `json:"actor_name,omitzero"`
	ChangedBySupport  bool            `json:"changed_by_support,omitzero"`
	CorrelationID     string          `json:"correlation_id,omitzero"`
	OccurredAt        time.Time       `json:"occurred_at"`
	DurationMs        int64           `json:"duration_ms"`
	Succeeded         bool            `json:"succeeded"`
	Payload           json.RawMessage `json:"payload,omitzero"`
}

// ListLeadHistoryResponse is the page GET /api/v1/crm/leads/{leadId}/history returns.
type ListLeadHistoryResponse struct {
	Events     []LeadHistoryEventDto `json:"events"`
	HasMore    bool                  `json:"has_more"`
	NextCursor string                `json:"next_cursor"` //nolint:tagliatelle // the API names it so
}
