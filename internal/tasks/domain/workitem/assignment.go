package workitem

import (
	"context"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Assignment is one row of a task's reassignment history (ADR 0076 A1): who moved the task from
// whom to whom, when, why and in which bulk batch. The repository writes it in the same
// transaction as the move, from the [ReassignedEvent], so every reassignment (single, bulk, and a
// task following its lead) leaves a durable row; rows are append-only and a member who has left
// stays on them.
type Assignment struct {
	ID               string
	WorkItemID       ID
	PreviousAssignee string
	Assignee         string
	AssignedBy       string // "" when platform staff made the move
	BySupport        bool   // platform staff made the move: the row names no member, never the operator
	Reason           string
	BatchID          string // "" for a single reassignment
	At               time.Time
}

// AssignmentLister reads a task's reassignment history. Writing is the repository's job (same
// transaction as the move); this is the read side, newest first, keyset-paged per ADR 0038.
type AssignmentLister interface {
	ListByWorkItem(ctx context.Context, tenantID tenant.ID, id ID, cursor pagination.Cursor, pageSize int) (pagination.Page[Assignment], error)
}
