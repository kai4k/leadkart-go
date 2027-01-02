//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.

// SQL-CONTRACT COVERAGE: the one-open-task-per-source constraint, rollback and missing row, tenant
// isolation, the overdue scan and the assignment history order.

package adapters_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/tasks/adapters"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

func sourced(t *testing.T, tid tenancy.ID, entityID string, due time.Time) *workitem.WorkItem {
	t.Helper()
	member := uuid.NewString()
	w, err := workitem.NewAutoCreated(workitem.AutoCreateParams{
		ID: workitem.ID(uuid.NewString()), TenantID: tid, Type: workitem.TypeFollowUp, Priority: workitem.PriorityMedium,
		Title: "Call", AssignedToMembershipID: member, AssignedByMembershipID: member, CreatedByMembershipID: member,
		DueAt: due, Now: due.Add(-48 * time.Hour),
		Source: workitem.Source{Module: "crm", EntityType: "call_log", EntityID: entityID},
	})
	require.NoError(t, err)
	return w
}

func TestWorkItemRepository_OneOpenTaskPerSource(t *testing.T) {
	t.Parallel()
	pool := sharedPG.Pool(t)
	repo := adapters.NewWorkItemRepository(pool, pg.NewTransactor(pool))
	tid, other := tenancy.ID(uuid.NewString()), tenancy.ID(uuid.NewString())
	due := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	source := uuid.NewString()

	first := sourced(t, tid, source, due)
	require.NoError(t, repo.Add(t.Context(), first))
	require.ErrorIs(t, repo.Add(t.Context(), sourced(t, tid, source, due)), workitem.ErrAlreadyExistsForSource)

	got, err := repo.GetOpenBySource(t.Context(), tid, "call_log", source)
	require.NoError(t, err)
	require.Equal(t, first.ID(), got.ID())
	_, err = repo.GetOpenBySource(t.Context(), other, "call_log", source)
	require.ErrorIs(t, err, workitem.ErrNotFound, "another tenant's source")

	require.NoError(t, repo.UpdateByID(t.Context(), tid, first.ID(), func(w *workitem.WorkItem) (bool, error) {
		return true, w.MarkOverdue(due.Add(time.Hour))
	}))
	got, err = repo.GetOpenBySource(t.Context(), tid, "call_log", source)
	require.NoError(t, err, "a late task is still open")
	require.Equal(t, first.ID(), got.ID())
	require.ErrorIs(t, repo.Add(t.Context(), sourced(t, tid, source, due)), workitem.ErrAlreadyExistsForSource, "a late task keeps its source")

	require.NoError(t, repo.UpdateByID(t.Context(), tid, first.ID(), func(w *workitem.WorkItem) (bool, error) {
		return true, w.Complete(w.AssignedToMembershipID(), due)
	}))
	_, err = repo.GetOpenBySource(t.Context(), tid, "call_log", source)
	require.ErrorIs(t, err, workitem.ErrNotFound, "a closed task is not open")
	require.NoError(t, repo.Add(t.Context(), sourced(t, tid, source, due)), "a closed task frees its source")
}

func TestWorkItemRepository_ReadsAndRollback(t *testing.T) {
	t.Parallel()
	repo, tid, id, _, now := newLockFixture(t)

	_, err := repo.GetByID(t.Context(), tenancy.ID(uuid.NewString()), id)
	require.ErrorIs(t, err, workitem.ErrNotFound, "another tenant")
	_, err = repo.GetByID(t.Context(), tid, workitem.ID(uuid.NewString()))
	require.ErrorIs(t, err, workitem.ErrNotFound, "missing row")

	boom := errors.New("boom")
	err = repo.UpdateByID(t.Context(), tid, id, func(w *workitem.WorkItem) (bool, error) {
		require.NoError(t, w.Start(w.AssignedToMembershipID(), now))
		return true, boom
	})
	require.ErrorIs(t, err, boom)
	require.NoError(t, repo.UpdateByID(t.Context(), tid, id, func(w *workitem.WorkItem) (bool, error) {
		return false, w.Start(w.AssignedToMembershipID(), now)
	}))
	got, err := repo.GetByID(t.Context(), tid, id)
	require.NoError(t, err)
	require.Equal(t, workitem.StatePending, got.State(), "neither change was saved")
}

// The overdue scan runs for every tenant at once.
func TestWorkItemRepository_ListOverdueCandidates(t *testing.T) {
	t.Parallel()
	pool := sharedPG.Pool(t)
	repo := adapters.NewWorkItemRepository(pool, pg.NewTransactor(pool))
	tid, other := tenancy.ID(uuid.NewString()), tenancy.ID(uuid.NewString())
	asOf := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)

	older := sourced(t, tid, uuid.NewString(), asOf.Add(-2*time.Hour))
	theirs := sourced(t, other, uuid.NewString(), asOf.Add(-time.Hour))
	notDue := sourced(t, tid, uuid.NewString(), asOf.Add(time.Hour))
	done := sourced(t, tid, uuid.NewString(), asOf.Add(-3*time.Hour))
	require.NoError(t, done.Complete(done.AssignedToMembershipID(), asOf))
	for _, w := range []*workitem.WorkItem{older, theirs, notDue, done} {
		require.NoError(t, repo.Add(t.Context(), w))
	}

	ids := func(tenant tenancy.ID, limit int) []workitem.ID {
		rows, err := repo.ListOverdueCandidates(t.Context(), tenant, asOf, limit)
		require.NoError(t, err)
		out := make([]workitem.ID, 0, len(rows))
		for _, w := range rows {
			out = append(out, w.ID())
		}
		return out
	}
	require.Equal(t, []workitem.ID{older.ID(), theirs.ID()}, ids("", 10))
	require.Equal(t, []workitem.ID{older.ID()}, ids(tid, 10))
	require.Equal(t, []workitem.ID{older.ID()}, ids("", 1))
}

func TestAssignmentHistoryPG_NewestFirstOwnTenantOnly(t *testing.T) {
	t.Parallel()
	pool := sharedPG.Pool(t)
	tx := pg.NewTransactor(pool)
	repo, history := adapters.NewWorkItemRepository(pool, tx), adapters.NewAssignmentHistoryPG(pool, tx)
	tid := tenancy.ID(uuid.NewString())
	now := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	w := sourced(t, tid, uuid.NewString(), now.Add(48*time.Hour))
	require.NoError(t, repo.Add(t.Context(), w))
	for i, to := range []string{uuid.NewString(), uuid.NewString()} {
		require.NoError(t, repo.UpdateByID(t.Context(), tid, w.ID(), func(w *workitem.WorkItem) (bool, error) {
			return true, w.Reassign(to, w.AssignedByMembershipID(), []string{"first", "second"}[i], now.Add(time.Duration(i)*time.Minute))
		}))
	}

	page, err := history.ListByWorkItem(t.Context(), tid, w.ID(), pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Len(t, page.Items, 2)
	require.Equal(t, []string{"second", "first"}, []string{page.Items[0].Reason, page.Items[1].Reason})

	page, err = history.ListByWorkItem(t.Context(), tenancy.ID(uuid.NewString()), w.ID(), pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Empty(t, page.Items, "another tenant")
}
