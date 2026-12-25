package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// WorkItemSubmittedV1 records that the assignee sent a WorkItem for review.
//
// Wire alias: `tasks.work_item_submitted.v1`.
type WorkItemSubmittedV1 struct {
	WorkItemID             uuid.UUID `json:"work_item_id"`
	TenantIDClaim          uuid.UUID `json:"tenant_id"`
	AssignedToMembershipID uuid.UUID `json:"assigned_to_membership_id"`
	ReviewerMembershipID   uuid.UUID `json:"reviewer_membership_id"`
	OccurredAtUTC          time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (WorkItemSubmittedV1) Topic() string { return "tasks.work_item_submitted.v1" }

// OccurredAt returns the domain timestamp.
func (e WorkItemSubmittedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e WorkItemSubmittedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// WorkItemReturnedV1 records that a reviewer sent a WorkItem back.
//
// Wire alias: `tasks.work_item_returned.v1`.
type WorkItemReturnedV1 struct {
	WorkItemID             uuid.UUID `json:"work_item_id"`
	TenantIDClaim          uuid.UUID `json:"tenant_id"`
	AssignedToMembershipID uuid.UUID `json:"assigned_to_membership_id"`
	ReviewedByMembershipID uuid.UUID `json:"reviewed_by_membership_id"`
	Comment                string    `json:"comment"`
	OccurredAtUTC          time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (WorkItemReturnedV1) Topic() string { return "tasks.work_item_returned.v1" }

// OccurredAt returns the domain timestamp.
func (e WorkItemReturnedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e WorkItemReturnedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// WorkItemDueSoonV1 records that the reminder of a WorkItem came due.
//
// Wire alias: `tasks.work_item_due_soon.v1`.
type WorkItemDueSoonV1 struct {
	WorkItemID             uuid.UUID `json:"work_item_id"`
	TenantIDClaim          uuid.UUID `json:"tenant_id"`
	AssignedToMembershipID uuid.UUID `json:"assigned_to_membership_id"`
	DueAtUTC               time.Time `json:"due_at_utc"`
	OccurredAtUTC          time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (WorkItemDueSoonV1) Topic() string { return "tasks.work_item_due_soon.v1" }

// OccurredAt returns the domain timestamp.
func (e WorkItemDueSoonV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e WorkItemDueSoonV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = WorkItemSubmittedV1{}
	_ TenantScoped = WorkItemReturnedV1{}
	_ TenantScoped = WorkItemDueSoonV1{}

	_ = register(WorkItemSubmittedV1{})
	_ = register(WorkItemReturnedV1{})
	_ = register(WorkItemDueSoonV1{})
)
