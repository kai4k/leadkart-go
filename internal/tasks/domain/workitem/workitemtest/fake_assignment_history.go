package workitemtest

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

var _ workitem.AssignmentLister = (*FakeRepository)(nil)

// ListByWorkItem makes the fake repository the reassignment history reader too: the SQL adapter
// writes a history row for every [workitem.ReassignedEvent] in the move's transaction, so the fake
// derives the same rows from the events it recorded. Newest first.
func (r *FakeRepository) ListByWorkItem(_ context.Context, tenantID tenant.ID, id workitem.ID, cursor pagination.Cursor, pageSize int) (pagination.Page[workitem.Assignment], error) {
	var rows []workitem.Assignment
	for i, e := range r.EmittedEventsByID[id] {
		ev, ok := e.(workitem.ReassignedEvent)
		if !ok {
			continue
		}
		// the id sorts by time, then by emission order, so two moves at one instant keep their order
		rows = append(rows, workitem.Assignment{
			ID: fmt.Sprintf("%020d-%08d", ev.At.UnixNano(), i), WorkItemID: ev.WorkItemID,
			PreviousAssignee: ev.PreviousAssignee, Assignee: ev.NewAssigneeMembershipID, AssignedBy: ev.ReassignedByMembershipID, BySupport: ev.ActOperatorID != "",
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
	return pagination.BuildPage(rows, pagination.ClampPageSize(pageSize), pagination.BindTenant(pagination.ListTasksAssignments, tenantID), func(a workitem.Assignment) pagination.Cursor {
		return pagination.Cursor{SortValue: a.At, ID: a.ID}
	})
}
