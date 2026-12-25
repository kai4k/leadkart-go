package workitem

import (
	"context"
	"errors"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// ----- Sentinel errors ------------------------------------------------------

// ErrNotFound is returned by Repository.GetByID when no work item
// exists for the supplied identifier (or RLS silently hides a
// cross-tenant row).
var ErrNotFound = errs.New(errs.KindNotFound, "work_item", "work item not found")

// ErrAlreadyExistsForSource is returned by Repository.Add when an
// auto-created task would violate the (source_entity_type,
// source_entity_id) partial unique index — i.e. a subscriber replay
// re-attempts a task that's still open. Subscriber-side handlers
// translate this into a no-op-ack.
var ErrAlreadyExistsForSource = errs.New(errs.KindAlreadyExists, "work_item",
	"open work item already exists for source entity")

// ----- Repository contract --------------------------------------------------

// Repository persists WorkItem aggregates. The contract is declared
// here in the domain package per Cheney "accept interfaces, return
// structs" — the CONSUMER (the application service) defines what it
// needs; adapters in internal/tasks/adapters/ implement.
//
// All methods MUST be safe for concurrent use by multiple goroutines.
//
// Tenant scoping (ADR 0062 — TDL canon): every method that takes an
// ID without an aggregate ALSO takes an EXPLICIT tenantID parameter.
// The adapter binds the GUC from the parameter at tx-begin (NOT from
// ctx). RLS remains the security backstop.
type Repository interface {
	// Add persists a brand-new work item from [NewManual] or
	// [NewAutoCreated]. The aggregate carries its own TenantID.
	// PullEvents drains inside the same transaction.
	//
	// Returns [ErrAlreadyExistsForSource] when the partial unique index
	// uq_tasks_source_open trips (subscriber-side idempotency).
	Add(ctx context.Context, w *WorkItem) error

	// UpdateByID loads the work item (scoped to tenantID), runs
	// updateFn (which mutates state via aggregate methods), then
	// persists + emits events — all in one transaction. TDL Sep 2024
	// canon.
	//
	// updateFn returns (true, nil) to commit; (false, nil) to abort
	// without changes; (_, err) to roll back.
	//
	// Returns [ErrNotFound] when the work item doesn't exist in the
	// tenant (or RLS hides it).
	UpdateByID(ctx context.Context, tenantID tenancy.ID, id ID, updateFn func(*WorkItem) (bool, error)) error

	// GetByID returns the work item from the supplied tenant or
	// [ErrNotFound]. Read-only path; does not drain events.
	GetByID(ctx context.Context, tenantID tenancy.ID, id ID) (*WorkItem, error)

	// GetOpenBySource returns the OPEN (pending / in_progress) work
	// item for the supplied source pair, or [ErrNotFound] when none
	// exists in the tenant. Used by the auto-complete-by-source flow
	// to find the matching CallbackReminder when a new CallLog logs
	// the corresponding callback.
	GetOpenBySource(ctx context.Context, tenantID tenancy.ID, entityType, entityID string) (*WorkItem, error)

	// ListPage is the cursor-paginated list endpoint per ADR 0038.
	// Sort tuple is (due_at DESC, id DESC). filter narrows the
	// returned set; all filter fields are optional (zero values mean
	// no filter).
	ListPage(ctx context.Context, tenantID tenancy.ID, filter ListFilter, cursor pagination.Cursor, pageSize int) (pagination.Page[*WorkItem], error)

	// ListOverdueCandidates returns up to `limit` work items in
	// pending/in_progress state whose due_at is strictly before
	// `asOf`. Used by the periodic overdue-scan job per BRD §6.8.
	// Cross-tenant (scanner runs under platform scope); tenantID is
	// optional and zero means "all tenants".
	ListOverdueCandidates(ctx context.Context, tenantID tenancy.ID, asOf time.Time, limit int) ([]*WorkItem, error)

	// CountDashboard returns the BRD §6.8 dashboard tallies for the caller's scope, the same
	// rule as the list (ADR 0076 V8): the work items assigned to one of visibleMembershipIDs
	// (inactive members included), plus those alsoAssignedBy made ("assigned by me", ""
	// for none). A nil visibleMembershipIDs counts the whole company. `asOf` is the
	// reference instant for Today (same calendar day) + CompletedToday.
	CountDashboard(ctx context.Context, tenantID tenancy.ID, visibleMembershipIDs []string, alsoAssignedBy string, asOf time.Time) (DashboardCounts, error)

	// CountOpenByState returns how many open tasks (pending, in progress, overdue) one member
	// holds: what a leaver leaves behind (ADR 0076 handover summary).
	CountOpenByState(ctx context.Context, tenantID tenancy.ID, assignee string) (OpenCounts, error)
}

// OpenCounts is the open tasks one member holds, by state.
type OpenCounts struct {
	Pending    int
	InProgress int
	Overdue    int
}

// MemberCounts is one member's open tasks for a dashboard; the three are disjoint.
type MemberCounts struct {
	Open     int64 // pending or in progress
	Overdue  int64
	InReview int64
}

// ListFilter narrows the work-item-list result set. All fields are
// optional (zero value disables the filter).
type ListFilter struct {
	State                  State
	Type                   Type
	Priority               Priority
	AssignedToMembershipID string
	BatchID                string
	// LeadID keeps the tasks raised for this CRM lead (ADR 0076 W7).
	LeadID string
	// Reviewer keeps tasks this member reviews (sorted list only).
	Reviewer string
	// ToReview is the to_review box: what waits on Reviewer, past the caller's scope, by due date.
	ToReview bool
	// OpenOnly keeps tasks that are not terminal: pending, in progress, in review or overdue.
	OpenOnly bool
	// WithoutLead keeps only tasks that belong to no CRM lead: a lead's tasks follow the lead
	// (crm.lead_assigned.v1), so a leaver's handover leaves them to that event (ADR 0077).
	WithoutLead bool
	DueBefore   time.Time
	DueAfter    time.Time

	// SelfFilter constrains the result set to work items assigned to one of these
	// members: the caller's scope (ADR 0076 section 2.3: themselves, or their
	// reporting subtree). nil = the whole company. ANDed with AssignedToMembershipID.
	SelfFilter []string
	// AlsoAssignedBy keeps work items that member ASSIGNED visible even when they sit
	// outside SelfFilter ("assigned by me"); only meaningful with a SelfFilter.
	AlsoAssignedBy string

	// The fields below drive the sorted list. Order is "due:asc", "created:desc" or "priority:desc" and picks the
	// read; empty keeps the fixed due-date order the hand-over and bulk reads page by, which ignores the rest.
	Order string
	// States, Types and Priorities keep tasks holding any of the values (empty: all), beside the single ones above.
	States     []State
	Types      []Type
	Priorities []Priority
	// Assignees keeps tasks assigned to any of these members: nil disables it, an empty set keeps nothing.
	Assignees []string
	// DueFrom (inclusive) and DueTo (exclusive) bound the due instant.
	DueFrom time.Time
	DueTo   time.Time
}

// DashboardCounts is the BRD §6.8 dashboard tally bundle.
type DashboardCounts struct {
	Today           int // open tasks due on the same calendar day as asOf
	Upcoming        int // open tasks due after asOf's calendar day
	Overdue         int // tasks in StateOverdue
	CompletedToday  int // tasks completed on the same calendar day as asOf
	TotalPending    int // tasks in StatePending
	TotalInProgress int // tasks in StateInProgress
}

// Compile-time guarantee that the sentinel errors are wrapped-comparable.
var _ = errors.Is
