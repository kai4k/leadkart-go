package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

type movedReminders struct{ rows []reminder.Assignment }

func (m movedReminders) ListByLead(_ context.Context, _ tenant.ID, _ crmlead.ID, _ pagination.Cursor, _ int) (pagination.Page[reminder.Assignment], error) {
	return pagination.Page[reminder.Assignment]{Items: m.rows, HasMore: true, NextCursor: "next"}, nil
}

// A reminder's move reads as a view that names who it left, who took it and who moved it; a move staff made
// names no member (never the operator), and the page's cursor passes through.
func TestListReminderAssignments_ProjectsTheMovesAndKeepsTheCursor(t *testing.T) {
	t.Parallel()
	at := pinnedNow()
	h := query.NewListReminderAssignmentsHandler(movedReminders{rows: []reminder.Assignment{
		{ID: "A1", ReminderID: "R1", LeadID: leadIDA, PreviousAssignee: "M1", Assignee: "M2", AssignedBy: "M3", Reason: "leaver", BatchID: "B1", At: at},
		{ID: "A2", ReminderID: "R2", LeadID: leadIDA, Assignee: "M2", BySupport: true, At: at.Add(-time.Hour)},
	}})

	page, err := h.Handle(t.Context(), query.ListReminderAssignmentsQuery{TenantID: testTenantID, LeadID: leadIDA, PageSize: 2})
	require.NoError(t, err)
	require.True(t, page.HasMore)
	require.Equal(t, "next", page.NextCursor)
	require.Equal(t, query.ReminderAssignmentView{ID: "A1", ReminderID: "R1", LeadID: leadIDA.String(), PreviousAssignee: "M1",
		Assignee: "M2", AssignedBy: "M3", Reason: "leaver", BatchID: "B1", AssignedAt: at}, page.Items[0])
	require.True(t, page.Items[1].BySupport)
	require.Empty(t, page.Items[1].AssignedBy)

	_, err = h.Handle(t.Context(), query.ListReminderAssignmentsQuery{LeadID: leadIDA})
	require.Error(t, err)
}
