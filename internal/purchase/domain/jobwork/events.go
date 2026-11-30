package jobwork

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Event is the sealed marker every job-work domain event satisfies.
type Event interface{ isJobWorkEvent() }

// The actions a [ChangedEvent] names.
const (
	ActionSent     = "sent"
	ActionReceived = "received"
)

// ChangedEvent fires when material is sent and when a receipt comes back.
type ChangedEvent struct {
	ChallanID   ID
	TenantID    tenant.ID
	JobWorkerID string
	Action      string
	At          time.Time
}

func (ChangedEvent) isJobWorkEvent() {}
