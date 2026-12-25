package jobs_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/tasks/app/command"
	"github.com/leadkart/leadkart-go/internal/tasks/app/jobs"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

type fakeDue struct{ items []*workitem.WorkItem }

func (f fakeDue) ListDueSoon(context.Context, time.Time, int) ([]*workitem.WorkItem, error) {
	return f.items, nil
}

type fakeReminder struct{ handled []workitem.ID }

func (f *fakeReminder) Handle(_ context.Context, cmd command.MarkRemindedCommand) error {
	f.handled = append(f.handled, cmd.WorkItemID)
	return errors.New("one failure must not stop the rest")
}

func TestDueSoonScan_RemindsEveryDueTask(t *testing.T) {
	t.Parallel()
	a, b, remind := newItem(t), newItem(t), &fakeReminder{}
	w := jobs.NewDueSoonScanWorker(fakeDue{[]*workitem.WorkItem{a, b}}, remind, slog.New(slog.NewTextHandler(io.Discard, nil)),
		func() time.Time { return pinnedNow })
	require.NoError(t, w.Work(t.Context(), nil))
	require.Equal(t, []workitem.ID{a.ID(), b.ID()}, remind.handled)
}
