package jobwork

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Event is the sealed marker every jobwork domain event satisfies.
type Event interface{ isJobWorkEvent() }

// One event per fact (design 2026-12-12 §4.6): each type names one thing that happened.

// Sent — material was sent to a job worker.
type Sent struct {
	ChallanID   ID
	TenantID    tenant.ID
	JobWorkerID string
	At          time.Time
}

func (Sent) isJobWorkEvent() {}

// Received — a job worker's receipt came back.
type Received struct {
	ChallanID   ID
	TenantID    tenant.ID
	JobWorkerID string
	At          time.Time
}

func (Received) isJobWorkEvent() {}
