//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/tasks/adapters"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// ADR 0077: a task moved by platform staff is stored with the operator's person and no member, reads
// back as support, and keeps its assigner; a member's move still names the member.
func TestStaffStamp_TaskHistoryRoundTrip(t *testing.T) {
	t.Parallel()
	pool := sharedPG.Pool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewWorkItemRepository(pool, tx)
	history := adapters.NewAssignmentHistoryPG(pool, tx)
	tid := tenant.ID(uuid.NewString())
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	leaver, heir, admin, operator := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	now := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)

	w, err := workitem.NewManual(workitem.NewParams{
		ID: workitem.ID(uuid.NewString()), TenantID: tid, Type: workitem.TypeFollowUp, Title: "Call",
		AssignedToMembershipID: leaver, AssignedByMembershipID: admin, CreatedByMembershipID: admin,
		DueAt: now.Add(time.Hour), Now: now,
	})
	require.NoError(t, err)
	require.NoError(t, repo.Add(ctx, w))

	batch := uuid.NewString()
	require.NoError(t, repo.UpdateByID(ctx, tid, w.ID(), func(x *workitem.WorkItem) (bool, error) {
		return true, x.ReassignInBatchAs(heir, "", operator, "Left the company", batch, now.Add(time.Minute))
	}))
	back, err := repo.GetByID(ctx, tid, w.ID())
	require.NoError(t, err)
	require.Equal(t, heir, back.AssignedToMembershipID())
	require.Equal(t, admin, back.AssignedByMembershipID(), "staff is nobody of the company: the assigner stays")

	page, err := history.ListByWorkItem(ctx, tid, w.ID(), pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.True(t, page.Items[0].BySupport)
	require.Empty(t, page.Items[0].AssignedBy)
	require.Equal(t, batch, page.Items[0].BatchID)
}
