package query

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// CountToReviewQuery asks how many tasks wait on the reviewer.
type CountToReviewQuery struct {
	TenantID tenancy.ID
	Reviewer string
}

// CountToReviewHandler runs CountToReviewQuery; the caller owns the scope check.
type CountToReviewHandler struct{ repo ReviewCounter }

// NewCountToReviewHandler wires the handler.
func NewCountToReviewHandler(repo ReviewCounter) CountToReviewHandler {
	if repo == nil {
		panic("query: NewCountToReviewHandler repo required")
	}
	return CountToReviewHandler{repo: repo}
}

// Handle returns the number waiting.
func (h CountToReviewHandler) Handle(ctx context.Context, q CountToReviewQuery) (int64, error) {
	if q.TenantID.IsZero() || q.Reviewer == "" {
		return 0, errors.New("tasks count to review: tenant and reviewer required")
	}
	n, err := h.repo.CountToReview(ctx, q.TenantID, q.Reviewer)
	if err != nil {
		return 0, fmt.Errorf("tasks count to review: %w", err)
	}
	return n, nil
}

// CountsByAssigneeQuery asks for the open work of a set of members.
type CountsByAssigneeQuery struct {
	TenantID tenancy.ID
	Members  []string
}

// CountsByAssigneeHandler runs CountsByAssigneeQuery; the caller owns the scope check.
type CountsByAssigneeHandler struct{ repo AssigneeCounter }

// NewCountsByAssigneeHandler wires the handler.
func NewCountsByAssigneeHandler(repo AssigneeCounter) CountsByAssigneeHandler {
	if repo == nil {
		panic("query: NewCountsByAssigneeHandler repo required")
	}
	return CountsByAssigneeHandler{repo: repo}
}

// Handle returns the counts by membership id; a member holding nothing is absent (zero value).
func (h CountsByAssigneeHandler) Handle(ctx context.Context, q CountsByAssigneeQuery) (map[string]workitem.MemberCounts, error) {
	if q.TenantID.IsZero() {
		return nil, errors.New("tasks counts by assignee: tenant required")
	}
	if len(q.Members) == 0 {
		return map[string]workitem.MemberCounts{}, nil
	}
	out, err := h.repo.CountsByAssignee(ctx, q.TenantID, q.Members)
	if err != nil {
		return nil, fmt.Errorf("tasks counts by assignee: %w", err)
	}
	return out, nil
}
