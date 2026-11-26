package workitemtest

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

var _ workitem.AssignmentLister = (*FakeRepository)(nil)

// ListByWorkItem makes the fake repository the reassignment history reader too: the SQL adapter
// writes a history row for every [workitem.ReassignedEvent] in the move's transaction, so the fake
// derives the same rows from the events it recorded. Newest first.
func (r *FakeRepository) ListByWorkItem(_ context.Context, _ tenant.ID, id workitem.ID, cursor pagination.Cursor, pageSize int) (pagination.Page[workitem.Assignment], error) {
	var rows []workitem.Assignment
	for _, e := range r.EmittedEventsByID[id] {
		ev, ok := e.(workitem.ReassignedEvent)
		if !ok {
			continue
		}
		rows = append(rows, workitem.Assignment{
			ID: strconv.FormatInt(ev.At.UnixNano(), 10) + "-" + ev.NewAssigneeMembershipID, WorkItemID: ev.WorkItemID,
			PreviousAssignee: ev.PreviousAssignee, Assignee: ev.NewAssigneeMembershipID, AssignedBy: ev.ReassignedByMembershipID,
			Reason: ev.Reason, BatchID: ev.BatchID, At: ev.At,
		})
	}
	slices.SortStableFunc(rows, func(a, b workitem.Assignment) int {
		if c := b.At.Compare(a.At); c != 0 {
			return c
		}
		return strings.Compare(b.ID, a.ID)
	})
	if cursor.ID != "" {
		rows = slices.DeleteFunc(rows, func(a workitem.Assignment) bool {
			c := a.At.Compare(cursor.SortValue)
			return c > 0 || (c == 0 && a.ID >= cursor.ID)
		})
	}
	return pagination.BuildPage(rows, pagination.ClampPageSize(pageSize), func(a workitem.Assignment) pagination.Cursor {
		return pagination.Cursor{SortValue: a.At, ID: a.ID}
	}), nil
}
