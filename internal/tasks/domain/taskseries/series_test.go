package taskseries_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/taskseries"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

func day(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }

func definition() taskseries.Definition {
	return taskseries.Definition{
		Title: "Count stock", Type: workitem.TypeManual, Priority: workitem.PriorityMedium,
		AssigneeID: uuid.NewString(), Recurrence: taskseries.Recurrence{Kind: taskseries.Daily},
		DueMinute: 600, StartsOn: day(2027, 1, 1),
	}
}

func newSeries(t *testing.T, d taskseries.Definition) *taskseries.Series {
	t.Helper()
	s, err := taskseries.New(taskseries.NewParams{
		ID: taskseries.ID(uuid.NewString()), TenantID: tenancy.ID(uuid.NewString()), CreatedBy: uuid.NewString(),
		Definition: d, BusinessDay: day(2027, 1, 4), Now: day(2027, 1, 4),
	})
	require.NoError(t, err)
	return s
}

func TestRecurrence_MonthlyOn31UsesTheLastDay(t *testing.T) {
	t.Parallel()
	r := taskseries.Recurrence{Kind: taskseries.Monthly, MonthDay: 31}
	require.Equal(t, day(2027, 2, 28), r.Next(day(2027, 1, 31)))
	require.Equal(t, day(2028, 2, 29), r.Next(day(2028, 1, 31)))
	require.Equal(t, day(2027, 3, 31), r.Next(day(2027, 2, 28)))
}

func TestRecurrence_WeeklyOnMondayAndThursday(t *testing.T) {
	t.Parallel()
	r := taskseries.Recurrence{Kind: taskseries.Weekly, Weekdays: []time.Weekday{time.Monday, time.Thursday}}
	require.Equal(t, day(2027, 1, 7), r.Next(day(2027, 1, 4)))
	require.Equal(t, day(2027, 1, 11), r.Next(day(2027, 1, 7)))
}

func TestSeries_LeadTypeRefused(t *testing.T) {
	t.Parallel()
	d := definition()
	d.Type = workitem.TypeFollowUp
	_, err := taskseries.New(taskseries.NewParams{
		ID: taskseries.ID(uuid.NewString()), TenantID: tenancy.ID(uuid.NewString()), CreatedBy: uuid.NewString(),
		Definition: d, BusinessDay: day(2027, 1, 4), Now: day(2027, 1, 4),
	})
	require.ErrorIs(t, err, taskseries.ErrInvalidType)
}

func TestSeries_DueMinuteEditDoesNotDuplicateAnOccurrence(t *testing.T) {
	t.Parallel()
	d := definition()
	s := newSeries(t, d)
	require.True(t, s.Occur(day(2027, 1, 4), 330, day(2027, 1, 4)))
	d.DueMinute = 900
	require.NoError(t, s.Change(d, day(2027, 1, 4)))
	require.False(t, s.Occur(day(2027, 1, 4), 330, day(2027, 1, 4)))
}

func TestSeries_PausedCreatesNothingAndResumeSkipsThePast(t *testing.T) {
	t.Parallel()
	s := newSeries(t, definition())
	require.True(t, s.Pause(uuid.NewString(), day(2027, 1, 4)))
	require.False(t, s.Occur(day(2027, 1, 9), 330, day(2027, 1, 9)))
	require.True(t, s.Resume(uuid.NewString(), day(2027, 1, 9), day(2027, 1, 9)))
	require.Equal(t, day(2027, 1, 9), s.NextOn())
}
