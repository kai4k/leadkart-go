package query

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// HandoverSummaryQuery asks what one member holds in Tasks (ADR 0076 handover): the tasks half of
// what a leaver leaves behind, next to the CRM half (leads by stage, pending reminders).
type HandoverSummaryQuery struct {
	TenantID tenant.ID
	Member   string
}

// HandoverSummaryView is the open tasks one member holds, by state.
type HandoverSummaryView struct {
	Pending    int
	InProgress int
	Overdue    int
}

// HandoverSummaryHandler runs the handover-summary query. The scope check (is this member inside
// the caller's scope) belongs to the caller: the handler answers for the member it is given.
type HandoverSummaryHandler struct {
	repo workitem.Repository
}

// NewHandoverSummaryHandler wires the handler.
func NewHandoverSummaryHandler(repo workitem.Repository) HandoverSummaryHandler {
	if repo == nil {
		panic("query: NewHandoverSummaryHandler repo required")
	}
	return HandoverSummaryHandler{repo: repo}
}

// Handle returns the member's open tasks by state.
func (h HandoverSummaryHandler) Handle(ctx context.Context, q HandoverSummaryQuery) (HandoverSummaryView, error) {
	if q.TenantID.IsZero() || q.Member == "" {
		return HandoverSummaryView{}, errors.New("tasks handover summary: tenant and member required")
	}
	c, err := h.repo.CountOpenByState(ctx, q.TenantID, q.Member)
	if err != nil {
		return HandoverSummaryView{}, fmt.Errorf("tasks handover summary: %w", err)
	}
	return HandoverSummaryView{Pending: c.Pending, InProgress: c.InProgress, Overdue: c.Overdue}, nil
}
