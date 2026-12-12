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

func TestHandoverSummaryHandler_CountsTheMembersOpenTasks(t *testing.T) {
	t.Parallel()
	repo := workitemtest.NewFakeRepository()
	tid, leaver, other := tenant.ID(uuid.NewString()), uuid.NewString(), uuid.NewString()
	seed(t, repo, tid, leaver, clockNow.Add(time.Hour))
	seed(t, repo, tid, leaver, clockNow.Add(2*time.Hour))
	seed(t, repo, tid, other, clockNow.Add(time.Hour))
	h := query.NewHandoverSummaryHandler(repo)

	got, err := h.Handle(t.Context(), query.HandoverSummaryQuery{TenantID: tid, Member: leaver})
	require.NoError(t, err)
	require.Equal(t, query.HandoverSummaryView{Pending: 2}, got)

	_, err = h.Handle(t.Context(), query.HandoverSummaryQuery{TenantID: tid})
	require.Error(t, err, "a member is required")
}
