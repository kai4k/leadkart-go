package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// TaskSeriesCreatedV1 records that a recurring task was made.
//
// Wire alias: `tasks.task_series_created.v1`.
type TaskSeriesCreatedV1 struct {
	SeriesID               uuid.UUID `json:"series_id"`
	TenantIDClaim          uuid.UUID `json:"tenant_id"`
	Title                  string    `json:"title"`
	AssignedToMembershipID uuid.UUID `json:"assigned_to_membership_id"`
	CreatedByMembershipID  uuid.UUID `json:"created_by_membership_id"`
	OccurredAtUTC          time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (TaskSeriesCreatedV1) Topic() string { return "tasks.task_series_created.v1" }

// OccurredAt returns the domain timestamp.
func (e TaskSeriesCreatedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e TaskSeriesCreatedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// TaskSeriesPausedV1 records that a recurring task was paused. ActorMembershipID is zero
// when a member leaving paused it.
//
// Wire alias: `tasks.task_series_paused.v1`.
type TaskSeriesPausedV1 struct {
	SeriesID          uuid.UUID `json:"series_id"`
	TenantIDClaim     uuid.UUID `json:"tenant_id"`
	ActorMembershipID uuid.UUID `json:"actor_membership_id"`
	OccurredAtUTC     time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (TaskSeriesPausedV1) Topic() string { return "tasks.task_series_paused.v1" }

// OccurredAt returns the domain timestamp.
func (e TaskSeriesPausedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e TaskSeriesPausedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// TaskSeriesResumedV1 records that a recurring task was resumed.
//
// Wire alias: `tasks.task_series_resumed.v1`.
type TaskSeriesResumedV1 struct {
	SeriesID          uuid.UUID `json:"series_id"`
	TenantIDClaim     uuid.UUID `json:"tenant_id"`
	ActorMembershipID uuid.UUID `json:"actor_membership_id"`
	OccurredAtUTC     time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (TaskSeriesResumedV1) Topic() string { return "tasks.task_series_resumed.v1" }

// OccurredAt returns the domain timestamp.
func (e TaskSeriesResumedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e TaskSeriesResumedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// TaskSeriesOccurredV1 records that one occurrence is due; Tasks raises its work item from it.
//
// Wire alias: `tasks.task_series_occurred.v1`.
type TaskSeriesOccurredV1 struct {
	SeriesID               uuid.UUID `json:"series_id"`
	TenantIDClaim          uuid.UUID `json:"tenant_id"`
	OccurrenceDate         string    `json:"occurrence_date"`
	DueAtUTC               time.Time `json:"due_at_utc"`
	Title                  string    `json:"title"`
	Description            string    `json:"description"`
	Type                   string    `json:"type"`
	Priority               string    `json:"priority"`
	AssignedToMembershipID uuid.UUID `json:"assigned_to_membership_id"`
	AssignedByMembershipID uuid.UUID `json:"assigned_by_membership_id"`
	ReviewRequired         bool      `json:"review_required"`
	ReviewerMembershipID   uuid.UUID `json:"reviewer_membership_id"`
	OccurredAtUTC          time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (TaskSeriesOccurredV1) Topic() string { return "tasks.task_series_occurred.v1" }

// OccurredAt returns the domain timestamp.
func (e TaskSeriesOccurredV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e TaskSeriesOccurredV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = TaskSeriesCreatedV1{}
	_ TenantScoped = TaskSeriesPausedV1{}
	_ TenantScoped = TaskSeriesResumedV1{}
	_ TenantScoped = TaskSeriesOccurredV1{}

	_ = register(TaskSeriesCreatedV1{})
	_ = register(TaskSeriesPausedV1{})
	_ = register(TaskSeriesResumedV1{})
	_ = register(TaskSeriesOccurredV1{})
)
