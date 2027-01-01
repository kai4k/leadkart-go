//go:build integration

// arch-test:no-synctest — the second writer blocks on a real Postgres row lock across the wire
// protocol, which a virtual clock cannot advance.
// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.

package adapters_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/tasks/adapters"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

func newLockFixture(t *testing.T) (*adapters.WorkItemRepository, tenancy.ID, workitem.ID, string, time.Time) {
	t.Helper()
	pool := sharedPG.Pool(t)
	repo := adapters.NewWorkItemRepository(pool, pg.NewTransactor(pool))
	now := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	tid := tenancy.ID(uuid.NewString())
	owner := uuid.NewString()
	id := workitem.ID(uuid.NewString())
	w, err := workitem.NewManual(workitem.NewParams{
		ID: id, TenantID: tid, Type: workitem.TypeFollowUp, Priority: workitem.PriorityMedium, Title: "Call",
		AssignedToMembershipID: owner, AssignedByMembershipID: owner, CreatedByMembershipID: owner,
		DueAt: now.Add(48 * time.Hour), Now: now,
	})
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), w))
	return repo, tid, id, owner, now
}

// Review G4 scope I-2: a reassignment makes the reassigner the assigner AND the row keeps it, so
// "assigned by me" follows the task out of the previous holder's hands.
func TestWorkItemRepository_ReassignPersistsTheNewAssigner(t *testing.T) {
	t.Parallel()
	repo, tid, id, owner, now := newLockFixture(t)
	target, mover := uuid.NewString(), uuid.NewString()
	require.NoError(t, repo.UpdateByID(t.Context(), tid, id, func(w *workitem.WorkItem) (bool, error) {
		require.NoError(t, w.Reassign(target, mover, "moved", now))
		return true, nil
	}))
	got, err := repo.GetByID(t.Context(), tid, id)
	require.NoError(t, err)
	require.Equal(t, target, got.AssignedToMembershipID())
	require.Equal(t, mover, got.AssignedByMembershipID())
	require.Equal(t, owner, got.CreatedByMembershipID(), "created_by is the permanent stamp")
	require.Equal(t, int64(1), got.Version(), "a screen must see the task changed")
}

// Review G4 scope I-3 and lifecycle I-2: UpdateByID loads the row FOR UPDATE. Two transactions on
// the same task cannot both read the open state: the second blocks until the first commits, then
// sees the completed task and cannot cancel it (no lost update, no resurrected or mixed row).
func TestWorkItemRepository_UpdateByIDLocksTheRow(t *testing.T) {
	t.Parallel()
	repo, tid, id, owner, now := newLockFixture(t)
	require.NoError(t, repo.UpdateByID(t.Context(), tid, id, func(w *workitem.WorkItem) (bool, error) {
		return true, w.Start(owner, now)
	}))

	// The first writer joins a transaction the test can name (its backend pid), so the lock proof is
	// about this holder and no other writer of the same statement.
	firstIn, release := make(chan struct{}), make(chan struct{})
	holder := make(chan uint32, 1)
	firstDone := make(chan error, 1)
	go func() {
		firstDone <- pg.NewTransactor(sharedPG.Pool(t)).WithinTenantTx(t.Context(), tenancy.ID(tid), func(ctx context.Context) error {
			tx, _ := pg.TxFromContext(ctx)
			holder <- tx.Conn().PgConn().PID()
			return repo.UpdateByID(ctx, tid, id, func(w *workitem.WorkItem) (bool, error) {
				close(firstIn)
				select { // hold the transaction open; a test that dies first cancels ctx, which rolls it back
				case <-release:
				case <-ctx.Done():
					return false, ctx.Err()
				}
				return true, w.Complete(owner, now)
			})
		})
	}()
	<-firstIn

	secondRead := make(chan struct{})
	secondDone := make(chan error, 1)
	go func() {
		secondDone <- repo.UpdateByID(t.Context(), tid, id, func(w *workitem.WorkItem) (bool, error) {
			close(secondRead)
			return true, w.Cancel(owner, "no longer needed", now)
		})
	}()

	// Deterministic, no timing window: either the second writer reads the row (no lock: fail at once) or
	// Postgres shows its load statement queued on the first writer's lock.
	if err := pgtest.RequireQueued(t.Context(), sharedPG.OwnerDSN(t), "%tasks.work_items%FOR UPDATE%", <-holder, secondRead); err != nil {
		close(release)
		t.Fatalf("the second writer must queue behind the first's row lock (UpdateByID locks the row): %v", err)
	}
	close(release)
	require.NoError(t, <-firstDone)
	err := <-secondDone
	require.True(t, errors.Is(err, workitem.ErrConflict), "second writer must see the completed task, got %v", err)

	got, err := repo.GetByID(t.Context(), tid, id)
	require.NoError(t, err)
	require.Equal(t, workitem.StateCompleted, got.State())
	require.True(t, got.CancelledAt().IsZero(), "a completed task carries no cancellation")
}

// Review G4 M-2: the dashboard counts take the list's rule: the scope's members plus "assigned by me";
// nil members count the whole company, an empty set counts nobody.
func TestWorkItemRepository_DashboardCountsFollowTheListRule(t *testing.T) {
	t.Parallel()
	repo, tid, _, owner, now := newLockFixture(t) // one pending task, assigned to and by owner
	other := uuid.NewString()
	count := func(members []string, by string) int {
		t.Helper()
		got, err := repo.CountDashboard(t.Context(), tid, members, by, now)
		require.NoError(t, err)
		return got.TotalPending
	}
	require.Equal(t, 1, count(nil, ""), "nil members: the whole company")
	require.Equal(t, 1, count([]string{owner}, ""), "assigned to a member")
	require.Equal(t, 0, count([]string{other}, ""), "outside the member set")
	require.Equal(t, 1, count([]string{other}, owner), "outside the set but assigned by me")
	require.Equal(t, 0, count([]string{}, ""), "an empty set counts nobody")
}

// The tenant predicate is explicit on the load: another company's id is simply not found.
func TestWorkItemRepository_OtherTenantsTaskIsNotFound(t *testing.T) {
	t.Parallel()
	repo, _, id, _, now := newLockFixture(t)
	err := repo.UpdateByID(t.Context(), tenancy.ID(uuid.NewString()), id, func(w *workitem.WorkItem) (bool, error) {
		return true, w.Reassign(uuid.NewString(), uuid.NewString(), "", now)
	})
	require.ErrorIs(t, err, workitem.ErrNotFound)
}

// The dashboard's "today" is the company's day, not the UTC day.
func TestWorkItemRepository_DashboardDaysAreTheCompanysDays(t *testing.T) {
	t.Parallel()
	repo, tid, _, owner, _ := newLockFixture(t)
	asOf := time.Date(2031, 3, 10, 4, 30, 0, 0, time.UTC) // 10:00 in the company's zone
	add := func(due time.Time) {
		w, err := workitem.NewManual(workitem.NewParams{
			ID: workitem.ID(uuid.NewString()), TenantID: tid, Type: workitem.TypeFollowUp, Priority: workitem.PriorityMedium, Title: "Call",
			AssignedToMembershipID: owner, AssignedByMembershipID: owner, CreatedByMembershipID: owner, DueAt: due, Now: asOf,
		})
		require.NoError(t, err)
		require.NoError(t, repo.Add(t.Context(), w))
	}
	add(time.Date(2031, 3, 9, 20, 30, 0, 0, time.UTC))  // 02:00 on the 10th: today
	add(time.Date(2031, 3, 10, 20, 30, 0, 0, time.UTC)) // 02:00 on the 11th: upcoming

	got, err := repo.CountDashboard(t.Context(), tid, nil, "", asOf)
	require.NoError(t, err)
	require.Equal(t, 1, got.Today, "today")
	require.Equal(t, 1, got.Upcoming, "upcoming")
}
