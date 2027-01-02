package command_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/tasks/app/command"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/taskseries"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/taskseries/taskseriestest"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

type zeroOffset struct{}

func (zeroOffset) OffsetMinutes(context.Context, tenancy.ID) (int, error) { return 0, nil }

func TestSeries_OnlyCreatorOrAnotherManagerWrites(t *testing.T) {
	t.Parallel()
	tenantID := tenancy.ID(uuid.NewString())
	creator, assignee, manager := uuid.NewString(), uuid.NewString(), uuid.NewString()
	s, err := taskseries.New(taskseries.NewParams{
		ID: taskseries.ID(uuid.NewString()), TenantID: tenantID, CreatedBy: creator, BusinessDay: fixedNow, Now: fixedNow,
		Definition: taskseries.Definition{
			Title: "Count stock", Type: workitem.TypeManual, Priority: workitem.PriorityMedium, AssigneeID: assignee,
			Recurrence: taskseries.Recurrence{Kind: taskseries.Daily}, DueMinute: 600, StartsOn: fixedNow,
		},
	})
	require.NoError(t, err)
	repo := taskseriestest.NewFakeRepository()
	require.NoError(t, repo.Add(t.Context(), s))
	deps := command.SeriesDeps{
		Repo: repo, Members: newFakeMemberships(assignee), Offsets: zeroOffset{}, Now: func() time.Time { return fixedNow },
	}
	change := command.NewChangeSeriesHandler(deps)
	pause := command.NewSetSeriesActiveHandler(deps)

	for name, tc := range map[string]struct {
		writer command.SeriesWriter
		err    error
	}{
		"the assignee, even with reassign": {command.SeriesWriter{Actor: assignee, MayReassign: mayAssign(assignee)}, command.ErrNotSeriesManager},
		"another without reassign":         {command.SeriesWriter{Actor: manager}, command.ErrNotSeriesManager},
		"a manager out of reach":           {command.SeriesWriter{Actor: manager, MayReassign: mayAssign()}, command.ErrNotSeriesManager},
		"the manager":                      {command.SeriesWriter{Actor: manager, MayReassign: mayAssign(assignee)}, nil},
		"the creator":                      {command.SeriesWriter{Actor: creator}, nil},
	} {
		require.ErrorIs(t, change.Handle(t.Context(), command.ChangeSeriesCommand{
			TenantID: tenantID, SeriesID: s.ID(), Writer: tc.writer,
			Edit: func(d taskseries.Definition) taskseries.Definition { return d },
		}), tc.err, name)
		require.ErrorIs(t, pause.Handle(t.Context(), command.SetSeriesActiveCommand{
			TenantID: tenantID, SeriesID: s.ID(), Writer: tc.writer,
		}), tc.err, name)
	}
}

func TestSeries_CreatorWithoutReassignKeepsTheAssignee(t *testing.T) {
	t.Parallel()
	tenantID := tenancy.ID(uuid.NewString())
	creator, assignee := uuid.NewString(), uuid.NewString()
	s, err := taskseries.New(taskseries.NewParams{
		ID: taskseries.ID(uuid.NewString()), TenantID: tenantID, CreatedBy: creator, BusinessDay: fixedNow, Now: fixedNow,
		Definition: taskseries.Definition{
			Title: "Count stock", Type: workitem.TypeManual, Priority: workitem.PriorityMedium, AssigneeID: assignee,
			Recurrence: taskseries.Recurrence{Kind: taskseries.Daily}, DueMinute: 600, StartsOn: fixedNow,
		},
	})
	require.NoError(t, err)
	repo := taskseriestest.NewFakeRepository()
	require.NoError(t, repo.Add(t.Context(), s))
	change := command.NewChangeSeriesHandler(command.SeriesDeps{
		Repo: repo, Members: newFakeMemberships(creator, assignee), Offsets: zeroOffset{}, Now: func() time.Time { return fixedNow },
	})

	err = change.Handle(t.Context(), command.ChangeSeriesCommand{
		TenantID: tenantID, SeriesID: s.ID(), Writer: command.SeriesWriter{Actor: creator},
		Edit: func(d taskseries.Definition) taskseries.Definition { d.AssigneeID = creator; return d },
	})

	require.ErrorIs(t, err, command.ErrNotSeriesManager)
}

// editedAfterRead stores another person's edit right after the handler's unlocked read.
type editedAfterRead struct {
	*taskseriestest.FakeRepository
	other func(*taskseries.Definition)
}

func (r editedAfterRead) GetByID(ctx context.Context, tenantID tenancy.ID, id taskseries.ID) (*taskseries.Series, error) {
	s, err := r.FakeRepository.GetByID(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	read := *s
	err = r.UpdateByID(ctx, tenantID, id, func(s *taskseries.Series) (bool, error) {
		def := s.Definition()
		r.other(&def)
		return true, s.Change(def, fixedNow)
	})
	return &read, err
}

func TestSeries_ChangeKeepsAnotherEditMadeAfterTheRead(t *testing.T) {
	t.Parallel()
	creator, assignee, successor := uuid.NewString(), uuid.NewString(), uuid.NewString()
	for name, tc := range map[string]struct {
		other func(*taskseries.Definition)
		err   error
	}{
		"another field":    {func(d *taskseries.Definition) { d.Title = "Count cold room" }, nil},
		"the people on it": {func(d *taskseries.Definition) { d.AssigneeID = successor }, command.ErrSeriesChanged},
	} {
		tenantID := tenancy.ID(uuid.NewString())
		s, err := taskseries.New(taskseries.NewParams{
			ID: taskseries.ID(uuid.NewString()), TenantID: tenantID, CreatedBy: creator, BusinessDay: fixedNow, Now: fixedNow,
			Definition: taskseries.Definition{
				Title: "Count stock", Type: workitem.TypeManual, Priority: workitem.PriorityMedium, AssigneeID: assignee,
				Recurrence: taskseries.Recurrence{Kind: taskseries.Daily}, DueMinute: 600, StartsOn: fixedNow,
			},
		})
		require.NoError(t, err)
		repo := taskseriestest.NewFakeRepository()
		require.NoError(t, repo.Add(t.Context(), s))
		change := command.NewChangeSeriesHandler(command.SeriesDeps{
			Repo: editedAfterRead{repo, tc.other}, Members: newFakeMemberships(assignee, successor),
			Offsets: zeroOffset{}, Now: func() time.Time { return fixedNow },
		})
		require.ErrorIs(t, change.Handle(t.Context(), command.ChangeSeriesCommand{
			TenantID: tenantID, SeriesID: s.ID(), Writer: command.SeriesWriter{Actor: creator},
			Edit: func(d taskseries.Definition) taskseries.Definition { d.DueMinute = 660; return d },
		}), tc.err, name)
		if tc.err == nil {
			got := repo.ByID[s.ID()].Definition()
			require.Equal(t, "Count cold room", got.Title, name)
			require.Equal(t, 660, got.DueMinute, name)
		}
	}
}
