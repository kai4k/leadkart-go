package crmlead

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// Event is the SEALED marker interface for CrmLead domain events.
// Sealed via the unexported isCrmLeadEvent() method so only types in
// this package can satisfy it — same shape as identity domain events.
//
// Domain events deliberately do NOT carry wire concerns (Topic / V1
// alias / occurred-at-as-method). Wire-versioning lives in
// internal/crm/integrationevents/*V1 per Vernon IDDD ch.8 — a v2 wire
// rename must NOT force a domain edit. The integration mapper in
// internal/crm/integrationevents/ type-switches on these structs and
// emits the canonical V1 envelope.
type Event interface {
	isCrmLeadEvent()
}

// RegisteredSource is how a lead came to be registered.
type RegisteredSource string

const (
	// RegisteredManual is a lead a person typed in.
	RegisteredManual RegisteredSource = "manual"
	// RegisteredPurchased is a lead the company bought.
	RegisteredPurchased RegisteredSource = "purchased"
	// RegisteredImport is a customer a workbook import landed.
	RegisteredImport RegisteredSource = "import"
)

// Registered fires when a CrmLead is registered, whatever made it: by hand ([New], [NewManual]), from a
// purchase ([NewFromPurchaseSnapshot]) or by a workbook import ([NewImported]). Origin is the import and the
// row's key; nil for a lead not imported. The adapter that drains a write batches the Registered events of
// one write into one integration event.
type Registered struct {
	LeadID   ID
	TenantID tenancy.ID
	Source   RegisteredSource
	Origin   *bulkimport.Origin
	Stage    Stage
	Assignee string // empty for a lead registered unassigned; set for a bought lead the buyer handed to a member (the assignment still follows as crm.lead_assigned.v1 in the same write)
	// PurchaseID is the purchase a bought lead came from; empty otherwise.
	PurchaseID string
	At         time.Time
}

func (Registered) isCrmLeadEvent() {}

// CustomerPhoneSetEvent fires when a customer (a converted lead) has a phone: it converted, was imported converted, or its
// phone was changed. The marketplace stops offering the company the listings of its own customers' numbers (PBI-19).
type CustomerPhoneSetEvent struct {
	LeadID    ID
	TenantID  tenancy.ID
	PhoneE164 string
	At        time.Time
}

func (CustomerPhoneSetEvent) isCrmLeadEvent() {}

// AssignedEvent fires when [Assign] changes the current assignee.
// PreviousAssignee is empty for the first assignment.
type AssignedEvent struct {
	LeadID                 ID
	TenantID               tenancy.ID
	PreviousAssignee       string // empty for first assignment
	AssigneeMembershipID   string
	AssignedByMembershipID string // empty when platform staff made the move
	ActOperatorID          string // the platform person behind a move made by staff; empty for a member
	Reason                 string
	At                     time.Time
	Version                int64  // the lead's assignment fencing token after this assignment
	BatchID                string // the bulk call that made it; empty for a single assignment
	Handover               bool   // the bulk call was a leaver's hand-over (BatchID is its id)
}

func (AssignedEvent) isCrmLeadEvent() {}

// StageChangedEvent fires when [ChangeStage] advances the stage.
// Convert / Lose use [ConvertedEvent] / [LostEvent] instead.
type StageChangedEvent struct {
	LeadID                ID
	TenantID              tenancy.ID
	OldStage              Stage
	NewStage              Stage
	ChangedByMembershipID string
	Reason                string
	At                    time.Time
	BatchID               string // the bulk call that made it; empty for a single change
}

func (StageChangedEvent) isCrmLeadEvent() {}

// TemperatureChangedEvent fires when [ChangeTemperature] updates the
// temperature axis.
type TemperatureChangedEvent struct {
	LeadID                ID
	TenantID              tenancy.ID
	OldTemperature        Temperature
	NewTemperature        Temperature
	ChangedByMembershipID string
	At                    time.Time
	BatchID               string // the bulk call that made it; empty for a single change
}

func (TemperatureChangedEvent) isCrmLeadEvent() {}

// ConvertedEvent fires when [Convert] terminally closes the lead as
// won. The future Orders module consumes this as the trigger to create
// a Quotation skeleton (per ADR 0060 contract for the v0.4+ Orders work).
type ConvertedEvent struct {
	LeadID                  ID
	TenantID                tenancy.ID
	ConvertedByMembershipID string
	At                      time.Time
	BatchID                 string // the bulk call that made it; empty for a single conversion
}

func (ConvertedEvent) isCrmLeadEvent() {}

// LostEvent fires when [Lose] terminally closes the lead as lost.
// Reason MUST be non-empty (audit doctrine).
type LostEvent struct {
	LeadID             ID
	TenantID           tenancy.ID
	LostByMembershipID string
	Reason             string
	ReasonCode         LostReasonCode
	At                 time.Time
	BatchID            string // the bulk call that made it; empty for a single loss
}

func (LostEvent) isCrmLeadEvent() {}

// ReopenedEvent fires when [CrmLead.Reopen] brings a lost lead back to contacted.
type ReopenedEvent struct {
	LeadID                 ID
	TenantID               tenancy.ID
	ReopenedByMembershipID string
	At                     time.Time
}

func (ReopenedEvent) isCrmLeadEvent() {}

// MergedEvent records a duplicate folded into another lead.
type MergedEvent struct {
	LoserID, WinnerID    ID
	TenantID             tenancy.ID
	MergedByMembershipID string
	At                   time.Time
}

func (MergedEvent) isCrmLeadEvent() {}

// ConversionUndoRequestedEvent asks Orders whether the customer can be given back.
type ConversionUndoRequestedEvent struct {
	LeadID                  ID
	TenantID                tenancy.ID
	RequestedByMembershipID string
	At                      time.Time
}

func (ConversionUndoRequestedEvent) isCrmLeadEvent() {}

// ConversionUndoneEvent records a lead that is no longer a customer.
type ConversionUndoneEvent struct {
	LeadID               ID
	TenantID             tenancy.ID
	ToStage              Stage
	UndoneByMembershipID string
	At                   time.Time
}

func (ConversionUndoneEvent) isCrmLeadEvent() {}
