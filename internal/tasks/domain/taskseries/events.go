package taskseries

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// CreatedEvent fires when a series is made.
type CreatedEvent struct {
	SeriesID   ID
	TenantID   tenancy.ID
	Title      string
	AssigneeID string
	CreatedBy  string
	At         time.Time
}

// PausedEvent fires when a series is paused; By is "" when a departure paused it.
type PausedEvent struct {
	SeriesID ID
	TenantID tenancy.ID
	By       string
	At       time.Time
}

// ResumedEvent fires when a series is resumed.
type ResumedEvent struct {
	SeriesID ID
	TenantID tenancy.ID
	By       string
	At       time.Time
}

// OccurredEvent fires once per occurrence and carries the task to raise.
type OccurredEvent struct {
	SeriesID       ID
	TenantID       tenancy.ID
	OccurrenceDate time.Time
	DueAt          time.Time
	Title          string
	Description    string
	Type           workitem.Type
	Priority       workitem.Priority
	AssigneeID     string
	AssignedBy     string
	ReviewRequired bool
	ReviewerID     string
	At             time.Time
}
