package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	"github.com/leadkart/leadkart-go/internal/crm/domain/calllog"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// What a person did on a lead stays visible after they leave (ADR 0076 section 5.3, the owner's rule
// "anything that person has done till date should be audited and visible even after they have
// left"). These reads return a lead's assignment history and call log for ANY member recorded on
// them, active or not; the rows name membership ids and are never filtered by who is active now.
// Who may read them is the lead's scope, checked by the caller before these run.

// AssignmentView is one row of a lead's assignment history.
type AssignmentView struct {
	ID               string
	LeadID           string
	PreviousAssignee string // "" on the first assignment
	Assignee         string
	AssignedBy       string // "" when platform staff made the move
	BySupport        bool   // platform staff made the move: the row names no member, never the operator (ADR 0077)
	Reason           string
	BatchID          string // set when a bulk transfer wrote the row
	AssignedAt       time.Time
}

// ListAssignmentHistoryQuery selects a lead's history, newest first, one page.
type ListAssignmentHistoryQuery struct {
	TenantID tenant.ID
	LeadID   crmlead.ID
	Cursor   pagination.Cursor
	PageSize int
}

// ListAssignmentHistoryHandler runs the assignment-history read.
type ListAssignmentHistoryHandler struct {
	history assignmenthistory.Repository
}

// NewListAssignmentHistoryHandler wires the handler.
func NewListAssignmentHistoryHandler(history assignmenthistory.Repository) ListAssignmentHistoryHandler {
	if history == nil {
		panic("query: NewListAssignmentHistoryHandler history repository required")
	}
	return ListAssignmentHistoryHandler{history: history}
}

// Handle returns one page of the lead's assignment history, newest first.
func (h ListAssignmentHistoryHandler) Handle(ctx context.Context, q ListAssignmentHistoryQuery) (pagination.Page[AssignmentView], error) {
	if q.TenantID.IsZero() || q.LeadID.IsZero() {
		return pagination.Page[AssignmentView]{}, errors.New("crm list_assignment_history: tenant and lead id required")
	}
	page, err := h.history.ListPageByLead(ctx, q.TenantID, q.LeadID, q.Cursor, pagination.ClampPageSize(q.PageSize))
	if err != nil {
		return pagination.Page[AssignmentView]{}, fmt.Errorf("crm list_assignment_history: %w", err)
	}
	views := make([]AssignmentView, 0, len(page.Items))
	for _, e := range page.Items {
		views = append(views, AssignmentView{
			ID: e.ID().String(), LeadID: e.LeadID().String(),
			PreviousAssignee: e.PreviousAssignee(), Assignee: e.AssigneeMembershipID(), AssignedBy: e.AssignedByMembershipID(), BySupport: e.ByStaff(),
			Reason: e.Reason(), BatchID: e.BatchID(), AssignedAt: e.AssignedAt(),
		})
	}
	return pagination.Page[AssignmentView]{Items: views, HasMore: page.HasMore, NextCursor: page.NextCursor}, nil
}

// CallLogView is one call logged on a lead.
type CallLogView struct {
	ID                  string
	LeadID              string
	Outcome             string
	Notes               string
	LoggedBy            string
	LoggedAt            time.Time
	CallbackWindowStart time.Time
	CallbackWindowEnd   time.Time
}

// ListCallLogsQuery selects a lead's calls, newest first, one page.
type ListCallLogsQuery struct {
	TenantID tenant.ID
	LeadID   crmlead.ID
	Cursor   pagination.Cursor
	PageSize int
}

// ListCallLogsHandler runs the call-log read.
type ListCallLogsHandler struct {
	calls calllog.Repository
}

// NewListCallLogsHandler wires the handler.
func NewListCallLogsHandler(calls calllog.Repository) ListCallLogsHandler {
	if calls == nil {
		panic("query: NewListCallLogsHandler call-log repository required")
	}
	return ListCallLogsHandler{calls: calls}
}

// Handle returns one page of the lead's call log, newest first.
func (h ListCallLogsHandler) Handle(ctx context.Context, q ListCallLogsQuery) (pagination.Page[CallLogView], error) {
	if q.TenantID.IsZero() || q.LeadID.IsZero() {
		return pagination.Page[CallLogView]{}, errors.New("crm list_call_logs: tenant and lead id required")
	}
	page, err := h.calls.ListPageByLead(ctx, q.TenantID, q.LeadID, q.Cursor, pagination.ClampPageSize(q.PageSize))
	if err != nil {
		return pagination.Page[CallLogView]{}, fmt.Errorf("crm list_call_logs: %w", err)
	}
	views := make([]CallLogView, 0, len(page.Items))
	for _, c := range page.Items {
		w := c.CallbackWindow()
		views = append(views, CallLogView{
			ID: c.ID().String(), LeadID: c.LeadID().String(), Outcome: c.Outcome().String(), Notes: c.Notes(),
			LoggedBy: c.LoggedByMembershipID(), LoggedAt: c.LoggedAt(), CallbackWindowStart: w.Start, CallbackWindowEnd: w.End,
		})
	}
	return pagination.Page[CallLogView]{Items: views, HasMore: page.HasMore, NextCursor: page.NextCursor}, nil
}
