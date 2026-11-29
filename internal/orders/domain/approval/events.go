package approval

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Event is the sealed marker every approval domain event satisfies.
type Event interface{ isApprovalEvent() }

// Ref is the state of a request at the moment of an event: the outbox row is the audit (ADR 0027).
type Ref struct {
	ID             ID
	TenantID       tenant.ID
	Kind           Kind
	Subject        Subject
	RequestedValue int64
	LimitAtRequest int64
	Requester      membership.ID
	RequesterRank  int
	State          State
	DecidedBy      membership.ID // "" until decided
	DecisionReason string
	WriteOffID     string
	At             time.Time
}

func (r *Request) snapshotRef() Ref {
	at := r.createdAt
	var by membership.ID
	if r.decidedAt != nil {
		at = *r.decidedAt
	}
	if r.decidedBy != nil {
		by = *r.decidedBy
	}
	return Ref{
		ID: r.id, TenantID: r.tenantID, Kind: r.kind, Subject: r.subject,
		RequestedValue: r.requestedValue, LimitAtRequest: r.limitAtRequest, Requester: r.requester,
		RequesterRank: r.requesterRank, State: r.state, DecidedBy: by, DecisionReason: r.decisionReason, WriteOffID: r.writeOffID, At: at,
	}
}

// RequestedEvent fires when a request is raised.
type RequestedEvent struct{ Request Ref }

func (RequestedEvent) isApprovalEvent() {}

// DecidedEvent fires on approve, reject, withdraw and supersede.
type DecidedEvent struct{ Request Ref }

func (DecidedEvent) isApprovalEvent() {}
