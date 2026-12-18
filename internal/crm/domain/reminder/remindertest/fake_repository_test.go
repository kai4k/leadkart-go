package remindertest_test

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder/remindertest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

const (
	tid      = tenant.ID("01923400-0000-7000-8000-aaaaaaaa0002")
	lead     = "01923400-0000-7000-8000-aaaaaaaa0003"
	assignee = "01923400-0000-7000-8000-aaaaaaaa0004"
)

var now = time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)

func seed(t *testing.T, repo *remindertest.FakeRepository, due time.Time) reminder.ID {
	t.Helper()
	id := reminder.ID(ids.NewV7().String())
	r, err := reminder.NewManualReminder(id, tid, lead, assignee, assignee, due, "call", now)
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), r))
	return id
}

// The fake agrees with the adapter: a callback that fails or declines leaves the stored reminder as it was.
func TestFake_AnUpdateThatFailsOrDeclinesChangesNothing(t *testing.T) {
	t.Parallel()
	repo := remindertest.NewFakeRepository()
	id := seed(t, repo, now.Add(time.Hour))
	boom := errors.New("boom")

	err := repo.UpdateByID(t.Context(), tid, id, func(r *reminder.Reminder) (bool, error) {
		require.NoError(t, r.Cancel(assignee, "done", now))
		return true, boom
	})
	require.ErrorIs(t, err, boom)
	require.NoError(t, repo.UpdateByID(t.Context(), tid, id, func(r *reminder.Reminder) (bool, error) {
		require.NoError(t, r.Cancel(assignee, "done", now))
		return false, nil
	}))
	got, err := repo.GetByID(t.Context(), tid, id)
	require.NoError(t, err)
	require.Equal(t, reminder.StatePending, got.State(), "neither attempt was stored")
}

func TestFake_FollowUpsPageByTheirCursor(t *testing.T) {
	t.Parallel()
	repo := remindertest.NewFakeRepository()
	for i := range 5 {
		seed(t, repo, now.Add(time.Duration(i+1)*time.Hour))
	}
	asc := listquery.Sort{Key: "due", Dir: listquery.Asc}
	var seen []time.Time
	cursor := pagination.Cursor{}
	for range 5 {
		page, err := repo.ListFollowUps(t.Context(), tid, reminder.FollowUpFilter{}, asc, cursor, 2)
		require.NoError(t, err)
		for _, r := range page.Items {
			seen = append(seen, r.DueAt())
		}
		if !page.HasMore {
			break
		}
		last := page.Items[len(page.Items)-1]
		cursor = pagination.Cursor{SortValue: last.DueAt(), ID: last.ID().String()}
	}
	require.Len(t, seen, 5, "every reminder once, none repeated or skipped")
	require.IsIncreasing(t, seen)
}
