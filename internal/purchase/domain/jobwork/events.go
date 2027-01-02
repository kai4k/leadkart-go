package jobwork

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// Event is the sealed marker every jobwork domain event satisfies.
type Event interface{ isJobWorkEvent() }

// One event per fact (design 2026-12-12 §4.6): each type names one thing that happened.

// Sent — material was sent to a job worker.
type Sent struct {
	ChallanID   ID
	TenantID    tenancy.ID
	JobWorkerID string
	At          time.Time
}

func (Sent) isJobWorkEvent() {}

// Received — a job worker's receipt came back.
type Received struct {
	ChallanID   ID
	TenantID    tenancy.ID
	JobWorkerID string
	At          time.Time
}

func (Received) isJobWorkEvent() {}

// Cancelled — a challan was cancelled: the material never left.
type Cancelled struct {
	ChallanID   ID
	TenantID    tenancy.ID
	JobWorkerID string
	At          time.Time
}

func (Cancelled) isJobWorkEvent() {}

// ReceiptCancelled — a receipt was cancelled: its quantities are with the job worker again.
type ReceiptCancelled struct {
	ChallanID   ID
	TenantID    tenancy.ID
	JobWorkerID string
	At          time.Time
}

func (ReceiptCancelled) isJobWorkEvent() {}
