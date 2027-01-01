// Package ports holds the Tasks module's inbound HTTP + subscriber
// adapters per ADR 0002 + the TDL hexagonal terminology canon.
//
// HTTP handlers translate request/response shapes into [app.Application]
// command + query calls. Per ADR 0046 the wire shapes here are
// MIRRORED in api/openapi.yaml — adding a route or field requires a
// paired spec update (CI-gated by the route-spec-drift test).
package ports

import "time"

// ----- Work-item read DTOs --------------------------------------------------

// WorkItemDto is the wire shape returned by GET /api/v1/tasks/work-items/{id}.
type WorkItemDto struct {
	// Version is the row's write count: a form keeps it to tell that the record changed.
	Version                int64     `json:"version"`
	ID                     string    `json:"id"`
	TenantID               string    `json:"tenant_id"`
	Type                   string    `json:"type"`
	Priority               string    `json:"priority"`
	State                  string    `json:"state"`
	Title                  string    `json:"title"`
	Description            string    `json:"description,omitzero"`
	AssignedToMembershipID string    `json:"assigned_to_membership_id"`
	AssignedByMembershipID string    `json:"assigned_by_membership_id"`
	DueAt                  time.Time `json:"due_at"`
	CompletedAt            time.Time `json:"completed_at,omitzero"`
	CancelledAt            time.Time `json:"cancelled_at,omitzero"`
	CancellationReason     string    `json:"cancellation_reason,omitzero"`
	BatchID                string    `json:"batch_id,omitzero"`
	LeadID                 string    `json:"lead_id,omitzero"`
	SourceModule           string    `json:"source_module,omitzero"`
	SourceEntityType       string    `json:"source_entity_type,omitzero"`
	SourceEntityID         string    `json:"source_entity_id,omitzero"`
	CreatedAt              time.Time `json:"created_at"`
	CreatedByMembershipID  string    `json:"created_by_membership_id"`
	ReviewRequired         bool      `json:"review_required"`
	ReviewerMembershipID   string    `json:"reviewer_membership_id,omitzero"`
	RemindBeforeMinutes    int       `json:"remind_before_minutes,omitzero"`
	SeriesID               string    `json:"series_id,omitzero"`
}

// ListWorkItemsResponse is the wire shape returned by GET /api/v1/tasks/work-items.
type ListWorkItemsResponse struct {
	Items      []WorkItemDto `json:"items"`
	HasMore    bool          `json:"has_more"`
	NextCursor string        `json:"next_cursor,omitzero"`
	// Sort is the sort the page is in, "key:dir".
	Sort string `json:"sort"`
}

// ----- Mutation requests + responses ---------------------------------------

// CreateWorkItemRequest is the body for POST /api/v1/tasks/work-items.
type CreateWorkItemRequest struct {
	Type                   string    `json:"type"`
	Priority               string    `json:"priority,omitzero"`
	Title                  string    `json:"title"`
	Description            string    `json:"description,omitzero"`
	AssignedToMembershipID string    `json:"assigned_to_membership_id"`
	BatchID                string    `json:"batch_id,omitzero"`
	DueAt                  time.Time `json:"due_at"`
	ReviewRequired         bool      `json:"review_required,omitzero"`
	// ReviewerMembershipID defaults to the caller, or to the assignee's manager for a task given to oneself.
	ReviewerMembershipID string `json:"reviewer_membership_id,omitzero"`
	RemindBeforeMinutes  int    `json:"remind_before_minutes,omitzero"`
}

// SubmitWorkItemRequest is the optional body of POST /api/v1/tasks/work-items/{id}/submit.
type SubmitWorkItemRequest struct {
	Note string `json:"note,omitzero"`
}

// ReviewDecisionRequest is the body of POST …/approve (optional) and …/return (comment required).
type ReviewDecisionRequest struct {
	Comment string `json:"comment,omitzero"`
}

// WorkItemReviewDto is one entry of GET /api/v1/tasks/work-items/{id}/reviews.
type WorkItemReviewDto struct {
	Decision       string    `json:"decision"`
	ByMembershipID string    `json:"by_membership_id"`
	Comment        string    `json:"comment,omitzero"`
	At             time.Time `json:"at"`
}

// ListWorkItemReviewsResponse is a task's review history, oldest first.
type ListWorkItemReviewsResponse struct {
	Items []WorkItemReviewDto `json:"items"`
}

// BulkReassignWorkItemsRequest is the body for POST /api/v1/tasks/work-items/bulk-reassign (ADR 0076
// L6), the twin of the CRM bulk-assign body. Name either work_item_ids (up to 500) or
// from_assignee_membership_id (every open task that member holds); never both. reason is required.
type BulkReassignWorkItemsRequest struct {
	ToAssigneeMembershipID   string   `json:"to_assignee_membership_id"`
	Reason                   string   `json:"reason"`
	WorkItemIDs              []string `json:"work_item_ids,omitzero"`
	FromAssigneeMembershipID string   `json:"from_assignee_membership_id,omitzero"`
}

// BulkReassignSkipped is a task one bulk call did not move.
type BulkReassignSkipped struct {
	WorkItemID string `json:"work_item_id"`
	Code       string `json:"code"`
}

// BulkReassignWorkItemsResponse is the answer of one bulk call: the batch id the moved tasks'
// events share, how many moved, the ones skipped, and how many more of the source member's open
// tasks match (call again while it is above zero).
type BulkReassignWorkItemsResponse struct {
	BatchID   string                `json:"batch_id"`
	Assigned  int                   `json:"assigned"`
	Skipped   []BulkReassignSkipped `json:"skipped"`
	Remaining int                   `json:"remaining"`
}

// HandoverSummaryResponse is GET /api/v1/tasks/work-items/handover-summary: the open tasks one
// member holds, within the caller's scope, so a manager sees what a leaver leaves behind.
type HandoverSummaryResponse struct {
	AssigneeMembershipID string         `json:"assignee_membership_id"`
	Open                 int            `json:"open"`
	OpenByState          map[string]int `json:"open_by_state"`
}

// CreateWorkItemResponse returns the new work-item ID.
type CreateWorkItemResponse struct {
	WorkItemID string `json:"work_item_id"`
}

// CancelWorkItemRequest is the body for POST /api/v1/tasks/work-items/{id}/cancel.
type CancelWorkItemRequest struct {
	Reason string `json:"reason"`
}

// ReassignWorkItemRequest is the body for POST /api/v1/tasks/work-items/{id}/reassign.
type ReassignWorkItemRequest struct {
	NewAssigneeMembershipID string `json:"new_assignee_membership_id"`
	Reason                  string `json:"reason,omitzero"`
}

// WorkItemAssignmentDto is one row of GET /api/v1/tasks/work-items/{workItemId}/assignments (ADR
// 0076 A1): who moved the task from whom to whom, when, why and in which bulk batch. Every id is a
// membership id; resolve names through the member names read, which includes members who have left.
type WorkItemAssignmentDto struct {
	ID               string    `json:"id"`
	WorkItemID       string    `json:"work_item_id"`
	PreviousAssignee string    `json:"previous_assignee_membership_id,omitzero"`
	Assignee         string    `json:"assignee_membership_id"`
	AssignedBy       string    `json:"assigned_by_membership_id,omitzero"` // absent when platform staff made the move
	BySupport        bool      `json:"by_support,omitzero"`                // platform staff made the move; never named (ADR 0077)
	Reason           string    `json:"reason,omitzero"`
	BatchID          string    `json:"batch_id,omitzero"`
	AssignedAt       time.Time `json:"assigned_at"`
}

// ListWorkItemAssignmentsResponse is a cursor page of a task's reassignment history, newest first.
type ListWorkItemAssignmentsResponse struct {
	Items      []WorkItemAssignmentDto `json:"items"`
	HasMore    bool                    `json:"has_more"`
	NextCursor string                  `json:"next_cursor,omitzero"`
}

// DashboardResponse is the wire shape for GET /api/v1/tasks/work-items/dashboard.
type DashboardResponse struct {
	Today           int `json:"today"`
	Upcoming        int `json:"upcoming"`
	Overdue         int `json:"overdue"`
	CompletedToday  int `json:"completed_today"`
	TotalPending    int `json:"total_pending"`
	TotalInProgress int `json:"total_in_progress"`
}
