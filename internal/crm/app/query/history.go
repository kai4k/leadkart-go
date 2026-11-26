package query

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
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
	AssignedBy       string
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
	rows, err := h.history.ListByLead(ctx, q.TenantID, q.LeadID)
	if err != nil {
		return pagination.Page[AssignmentView]{}, fmt.Errorf("crm list_assignment_history: %w", err)
	}
	views := make([]AssignmentView, 0, len(rows))
	for _, e := range rows {
		views = append(views, AssignmentView{
			ID: e.ID().String(), LeadID: e.LeadID().String(),
			PreviousAssignee: e.PreviousAssignee(), Assignee: e.AssigneeMembershipID(), AssignedBy: e.AssignedByMembershipID(),
			Reason: e.Reason(), BatchID: e.BatchID(), AssignedAt: e.AssignedAt(),
		})
	}
	return pageNewestFirst(views, q.Cursor, q.PageSize, func(v AssignmentView) (time.Time, string) { return v.AssignedAt, v.ID }), nil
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
	rows, err := h.calls.ListByLead(ctx, q.TenantID, q.LeadID)
	if err != nil {
		return pagination.Page[CallLogView]{}, fmt.Errorf("crm list_call_logs: %w", err)
	}
	views := make([]CallLogView, 0, len(rows))
	for _, c := range rows {
		w := c.CallbackWindow()
		views = append(views, CallLogView{
			ID: c.ID().String(), LeadID: c.LeadID().String(), Outcome: c.Outcome().String(), Notes: c.Notes(),
			LoggedBy: c.LoggedByMembershipID(), LoggedAt: c.LoggedAt(), CallbackWindowStart: w.Start, CallbackWindowEnd: w.End,
		})
	}
	return pageNewestFirst(views, q.Cursor, q.PageSize, func(v CallLogView) (time.Time, string) { return v.LoggedAt, v.ID }), nil
}

// pageNewestFirst orders items newest first by (time, id), drops everything up to the cursor and
// returns one page (ADR 0038). A lead's history is a short list, so the page is cut in memory.
func pageNewestFirst[T any](items []T, cursor pagination.Cursor, pageSize int, key func(T) (time.Time, string)) pagination.Page[T] { // arch-test:bare-any-generic — pure container helper.
	slices.SortFunc(items, func(a, b T) int {
		ta, ia := key(a)
		tb, ib := key(b)
		if c := tb.Compare(ta); c != 0 {
			return c
		}
		return strings.Compare(ib, ia)
	})
	if cursor != (pagination.Cursor{}) {
		items = slices.DeleteFunc(items, func(it T) bool {
			t, id := key(it)
			return t.After(cursor.SortValue) || (t.Equal(cursor.SortValue) && id >= cursor.ID)
		})
	}
	size := pagination.ClampPageSize(pageSize)
	if len(items) > size+1 {
		items = items[:size+1]
	}
	return pagination.BuildPage(items, size, func(it T) pagination.Cursor {
		t, id := key(it)
		return pagination.Cursor{SortValue: t, ID: id}
	})
}
