package query_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/tasks/app/query"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem/workitemtest"
)

var clockNow = time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)

// seed adds one pending task assigned to assignee, due at due.
func seed(t *testing.T, repo *workitemtest.FakeRepository, tid tenant.ID, assignee string, due time.Time) *workitem.WorkItem {
	t.Helper()
	w, err := workitem.NewManual(workitem.NewParams{
		ID: workitem.ID(uuid.NewString()), TenantID: tid, Type: workitem.TypeFollowUp, Priority: workitem.PriorityMedium, Title: "Call",
		AssignedToMembershipID: assignee, AssignedByMembershipID: assignee, CreatedByMembershipID: assignee, DueAt: due, Now: clockNow,
	})
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), w))
	return w
}

func TestGetWorkItemHandler_AnswersTheViewOrNotFound(t *testing.T) {
	t.Parallel()
	repo := workitemtest.NewFakeRepository()
	tid, me := tenant.ID(uuid.NewString()), uuid.NewString()
	w := seed(t, repo, tid, me, clockNow.Add(time.Hour))
	h := query.NewGetWorkItemHandler(repo)

	got, err := h.Handle(t.Context(), query.GetWorkItemQuery{TenantID: tid, WorkItemID: w.ID()})
	require.NoError(t, err)
	require.Equal(t, me, got.AssignedToMembershipID)

	_, err = h.Handle(t.Context(), query.GetWorkItemQuery{TenantID: tid, WorkItemID: workitem.ID(uuid.NewString())})
	require.ErrorIs(t, err, query.ErrWorkItemNotFound)
	_, err = h.Handle(t.Context(), query.GetWorkItemQuery{TenantID: tenant.ID(uuid.NewString()), WorkItemID: w.ID()})
	require.ErrorIs(t, err, query.ErrWorkItemNotFound, "another company's task is not found")
}

func TestListWorkItemsHandler_PagesTheScope(t *testing.T) {
	t.Parallel()
	repo := workitemtest.NewFakeRepository()
	tid, me, other := tenant.ID(uuid.NewString()), uuid.NewString(), uuid.NewString()
	seed(t, repo, tid, me, clockNow.Add(time.Hour))
	seed(t, repo, tid, other, clockNow.Add(2*time.Hour))
	h := query.NewListWorkItemsHandler(repo)

	all, err := h.Handle(t.Context(), query.ListWorkItemsQuery{TenantID: tid, Cursor: pagination.Cursor{}, PageSize: 10})
	require.NoError(t, err)
	require.Len(t, all.Items, 2)

	mine, err := h.Handle(t.Context(), query.ListWorkItemsQuery{TenantID: tid, PageSize: 10, SelfFilter: []string{me}})
	require.NoError(t, err)
	require.Len(t, mine.Items, 1)
	require.Equal(t, me, mine.Items[0].AssignedToMembershipID)
}

func TestDashboardHandler_CountsAsOfTheInjectedClock(t *testing.T) {
	t.Parallel()
	repo := workitemtest.NewFakeRepository()
	tid, me := tenant.ID(uuid.NewString()), uuid.NewString()
	seed(t, repo, tid, me, clockNow.Add(48*time.Hour))
	h := query.NewDashboardHandler(repo, func() time.Time { return clockNow })

	got, err := h.Handle(t.Context(), query.DashboardQuery{TenantID: tid, Members: []string{me}})
	require.NoError(t, err)
	require.Equal(t, 1, got.Upcoming, "due in two days is upcoming as of the injected clock")
	require.Equal(t, 1, got.TotalPending)

	late := query.NewDashboardHandler(repo, func() time.Time { return clockNow.Add(72 * time.Hour) })
	got, err = late.Handle(t.Context(), query.DashboardQuery{TenantID: tid, Members: []string{me}})
	require.NoError(t, err)
	require.Zero(t, got.Upcoming, "a later clock moves the day the counts are as of")
}

func TestNewDashboardHandler_PanicsOnNilNow(t *testing.T) {
	t.Parallel()
	require.Panics(t, func() { query.NewDashboardHandler(workitemtest.NewFakeRepository(), nil) })
}
