package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// ReviewView is one entry of a task's review history.
type ReviewView struct {
	Decision string
	ActorID  string
	Comment  string
	At       time.Time
}

// ListReviewsQuery selects one task's review history.
type ListReviewsQuery struct {
	TenantID   tenancy.ID
	WorkItemID workitem.ID
}

// ListReviewsHandler answers the review history, oldest first. The caller checks that the task is visible.
type ListReviewsHandler struct {
	repo WorkItemLoader
}

// NewListReviewsHandler wires the handler.
func NewListReviewsHandler(repo WorkItemLoader) ListReviewsHandler {
	if repo == nil {
		panic("query: NewListReviewsHandler repo required")
	}
	return ListReviewsHandler{repo: repo}
}

// Handle returns the history.
func (h ListReviewsHandler) Handle(ctx context.Context, q ListReviewsQuery) ([]ReviewView, error) {
	w, err := h.repo.GetByID(ctx, q.TenantID, q.WorkItemID)
	if errors.Is(err, workitem.ErrNotFound) {
		return nil, ErrWorkItemNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("tasks list_reviews: %w", err)
	}
	out := make([]ReviewView, 0, len(w.Reviews()))
	for _, r := range w.Reviews() {
		out = append(out, ReviewView{Decision: string(r.Decision), ActorID: r.ActorID, Comment: r.Comment, At: r.At})
	}
	return out, nil
}
