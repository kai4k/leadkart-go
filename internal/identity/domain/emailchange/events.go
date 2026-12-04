package emailchange

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Event is the sealed marker of the request's domain events. They carry no address: the
// person's EmailChangedEvent records the old and new email when an approval applies it.
type Event interface{ isEmailChangeEvent() }

// RequestedEvent records that a request was made.
type RequestedEvent struct {
	RequestID             ID
	TenantID              tenant.ID
	RequesterMembershipID membership.ID
	PersonID              person.ID
	Approver              Approver
	// RequesterRank is the requester's rank when they asked (not stored on the request):
	// the notice goes to a member who outranks it (review ACR-I4).
	RequesterRank int
	At            time.Time
}

// ApprovedEvent records that a request was approved (the person's email changed with it).
type ApprovedEvent struct {
	RequestID ID
	TenantID  tenant.ID
	PersonID  person.ID
	DecidedBy Decider
	At        time.Time
}

// DeniedEvent records that a request was denied, with the reason the requester is told.
type DeniedEvent struct {
	RequestID             ID
	TenantID              tenant.ID
	RequesterMembershipID membership.ID
	PersonID              person.ID
	DecidedBy             Decider
	Reason                string
	At                    time.Time
}

// CancelledEvent records that a request was cancelled, and why; By is who caused it (zero for staff).
type CancelledEvent struct {
	RequestID ID
	TenantID  tenant.ID
	PersonID  person.ID
	Cause     CancelCause
	By        membership.ID
	At        time.Time
}

// ReroutedEvent records that a pending company request became LeadKart staff's: the requester
// came to hold a rank only staff decide. Staff are told it waits.
type ReroutedEvent struct {
	RequestID             ID
	TenantID              tenant.ID
	RequesterMembershipID membership.ID
	PersonID              person.ID
	At                    time.Time
}

func (RequestedEvent) isEmailChangeEvent() {}
func (ReroutedEvent) isEmailChangeEvent()  {}
func (ApprovedEvent) isEmailChangeEvent()  {}
func (DeniedEvent) isEmailChangeEvent()    {}
func (CancelledEvent) isEmailChangeEvent() {}
