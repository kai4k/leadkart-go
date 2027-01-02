package subscribers_test

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/tasks/app/command"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/taskseries"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/taskseries/taskseriestest"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem/workitemtest"
	"github.com/leadkart/leadkart-go/internal/tasks/integrationevents"
	"github.com/leadkart/leadkart-go/internal/tasks/ports/subscribers"
)

type nobodyCurrent struct{}

func (nobodyCurrent) ExistsCurrentInTenant(context.Context, tenancy.ID, string) (bool, error) {
	return false, nil
}

func (nobodyCurrent) ManagerOf(context.Context, tenancy.ID, string) (string, error) { return "", nil }

// A series whose assignee has left is paused, where it shows, instead of skipping every day unseen.
func TestSeriesOccurred_PausesTheSeriesOfADepartedMember(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	tid, assignee := uuid.New(), uuid.New()
	series := taskseriestest.NewFakeRepository()
	sid := taskseries.ID(uuid.NewString())
	s, err := taskseries.New(taskseries.NewParams{
		ID: sid, TenantID: tenancy.ID(tid.String()), CreatedBy: uuid.NewString(), BusinessDay: now, Now: now,
		Definition: taskseries.Definition{
			Title: "Stock count", Type: workitem.TypeManual, Priority: workitem.Priority("medium"),
			AssigneeID: assignee.String(), StartsOn: now, Recurrence: taskseries.Recurrence{Kind: taskseries.Daily},
		},
	})
	require.NoError(t, err)
	require.NoError(t, series.Add(t.Context(), s))
	sub := subscribers.NewSeriesOccurredSubscriber(
		command.NewCreateWorkItemHandler(workitemtest.NewFakeRepository(), nobodyCurrent{}, func() time.Time { return now }, func() workitem.ID { return workitem.ID(uuid.NewString()) }),
		command.NewPauseDepartedSeriesHandler(series, func() time.Time { return now }),
		slog.New(slog.NewTextHandler(io.Discard, nil)))

	occurred := &integrationevents.TaskSeriesOccurredV1{
		SeriesID: uuid.MustParse(sid.String()), TenantIDClaim: tid, OccurrenceDate: "2026-11-26", Type: "manual", Priority: "medium",
		Title: "Stock count", AssignedToMembershipID: uuid.New(), AssignedByMembershipID: uuid.New(), DueAtUTC: now.Add(time.Hour),
	}
	require.NoError(t, sub.Handle(t.Context(), occurred))
	require.True(t, series.ByID[sid].Active(), "an occurrence of an earlier assignee pauses nothing")

	occurred.AssignedToMembershipID = assignee
	require.NoError(t, sub.Handle(t.Context(), occurred))
	require.False(t, series.ByID[sid].Active())
	require.Empty(t, series.ByID[sid].PausedBy(), "no member paused it")
}
