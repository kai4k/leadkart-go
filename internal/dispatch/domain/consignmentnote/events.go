package consignmentnote

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// Event is the sealed marker every domain event satisfies.
type Event interface{ isConsignmentNoteEvent() }

// CreatedEvent fires on ctor (a pending ConsignmentNote slot is born).
// Typically driven by the OrderPacked subscriber.
type CreatedEvent struct {
	ConsignmentNoteID     ID
	TenantID              tenancy.ID
	OrderID               OrderID
	CarrierName           string
	BoxCount              int32
	WeightGrams           int64
	ExpectedDeliveryAt    *time.Time
	CreatedAt             time.Time
	CreatedByMembershipID memberid.ID
}

func (CreatedEvent) isConsignmentNoteEvent() {}

// StatusChangedEvent fires on every advance + on terminal transitions.
// The (PriorStatus, NewStatus) pair lets subscribers route on either
// side without losing context — in particular, the Orders subscriber
// filters NewStatus=delivered to drive its own state transition.
type StatusChangedEvent struct {
	ConsignmentNoteID        ID
	TenantID                 tenancy.ID
	OrderID                  OrderID
	PriorStatus              Status
	NewStatus                Status
	TransitionedAt           time.Time
	TransitionedByMembership memberid.ID
}

func (StatusChangedEvent) isConsignmentNoteEvent() {}

// DispatchRequestedEvent fires when a dispatch attempt starts (pending or dispatch_failed → dispatching) and
// again, with the same attempt id, when a stalled attempt is sent again. Orders answers it.
type DispatchRequestedEvent struct {
	ConsignmentNoteID ID
	TenantID          tenancy.ID
	OrderID           OrderID
	AttemptID         string
	DocketNumber      string
	RequestedBy       memberid.ID
	RequestedAt       time.Time
}

func (DispatchRequestedEvent) isConsignmentNoteEvent() {}

// DispatchFailedEvent fires when an attempt ends refused (dispatching → dispatch_failed). Code is the
// refusing module's code; the note may be dispatched again.
type DispatchFailedEvent struct {
	ConsignmentNoteID ID
	TenantID          tenancy.ID
	OrderID           OrderID
	AttemptID         string
	Code              FailureCode
	RequestedBy       memberid.ID
	FailedAt          time.Time
}

func (DispatchFailedEvent) isConsignmentNoteEvent() {}

// DeliveryCorrectedEvent fires when a recorded delivery is taken back: the order is not delivered after all.
type DeliveryCorrectedEvent struct {
	ConsignmentNoteID ID
	TenantID          tenancy.ID
	OrderID           OrderID
	CorrectedBy       memberid.ID
	CorrectedAt       time.Time
}

func (DeliveryCorrectedEvent) isConsignmentNoteEvent() {}
