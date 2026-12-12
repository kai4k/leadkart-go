package query_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/tasks/app/query"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem/workitemtest"
)

func TestListAssignmentsHandler_NewestFirstWithMembershipIDs(t *testing.T) {
	t.Parallel()
	repo := workitemtest.NewFakeRepository()
	tid, a, b, c := tenant.ID(uuid.NewString()), uuid.NewString(), uuid.NewString(), uuid.NewString()
	w := seed(t, repo, tid, a, clockNow.Add(time.Hour))
	require.NoError(t, w.Reassign(b, a, "cover", clockNow.Add(time.Minute)))
	require.NoError(t, w.Reassign(c, a, "again", clockNow.Add(2*time.Minute)))
	repo.EmittedEventsByID[w.ID()] = append(repo.EmittedEventsByID[w.ID()], w.PullEvents()...)
	h := query.NewListAssignmentsHandler(repo)

	page, err := h.Handle(t.Context(), query.ListAssignmentsQuery{TenantID: tid, WorkItemID: w.ID(), PageSize: 10})
	require.NoError(t, err)
	require.Len(t, page.Items, 2)
	require.Equal(t, c, page.Items[0].Assignee, "newest first")
	require.Equal(t, b, page.Items[1].Assignee)

	_, err = h.Handle(t.Context(), query.ListAssignmentsQuery{TenantID: tid})
	require.Error(t, err, "a work item id is required")
}
