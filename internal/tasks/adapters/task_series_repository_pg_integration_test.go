//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared test database.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/tasks/adapters"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/taskseries"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// SQL-contract: UpdateTaskSeries stores no paused_by for a pause no member made.
func TestTaskSeriesRepository_PauseByADeparture(t *testing.T) {
	t.Parallel()
	pool := sharedPG.Pool(t)
	repo := adapters.NewTaskSeriesRepository(pool, pg.NewTransactor(pool))
	tid := tenancy.ID(uuid.NewString())
	ctx := tenancy.WithID(t.Context(), tid)
	assignee := uuid.NewString()
	now := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	s, err := taskseries.New(taskseries.NewParams{
		ID: taskseries.ID(uuid.NewString()), TenantID: tid, CreatedBy: uuid.NewString(), BusinessDay: now, Now: now,
		Definition: taskseries.Definition{
			Title: "Call", Type: workitem.TypeManual, Priority: workitem.PriorityMedium, AssigneeID: assignee,
			Recurrence: taskseries.Recurrence{Kind: taskseries.Daily}, DueMinute: 600, StartsOn: now,
		},
	})
	require.NoError(t, err)
	require.NoError(t, repo.Add(ctx, s))

	require.NoError(t, repo.UpdateByID(ctx, tid, s.ID(), func(x *taskseries.Series) (bool, error) {
		return x.PauseDeparted(assignee, "", now.Add(time.Minute)), nil
	}))

	back, err := repo.GetByID(ctx, tid, s.ID())
	require.NoError(t, err)
	require.False(t, back.Active())
	require.Empty(t, back.PausedBy())
}
