package jobs_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/tasks/app/command"
	"github.com/leadkart/leadkart-go/internal/tasks/app/jobs"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// pinnedNow is the only clock in this file: the worker takes its own injected,
// so nothing here needs the wall clock (TestArch_NoTimeNowInTests).
var pinnedNow = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

type fakeCandidates struct {
	items    []*workitem.WorkItem
	err      error
	gotAsOf  time.Time
	gotLimit int
}

func (f *fakeCandidates) ListOverdueCandidates(_ context.Context, _ tenant.ID, asOf time.Time, limit int) ([]*workitem.WorkItem, error) {
	f.gotAsOf, f.gotLimit = asOf, limit
	if f.err != nil {
		return nil, f.err
	}
	return f.items, nil
}

type fakeMarker struct {
	handled []string
	failOn  string
}

func (f *fakeMarker) Handle(_ context.Context, cmd command.MarkOverdueCommand) error {
	f.handled = append(f.handled, cmd.WorkItemID.String())
	if cmd.WorkItemID.String() == f.failOn {
		return errors.New("mark failed")
	}
	return nil
}

func newItem(t *testing.T) *workitem.WorkItem {
	t.Helper()
	w, err := workitem.NewManual(workitem.NewParams{
		ID:                     workitem.ID(uuid.NewString()),
		TenantID:               tenant.ID(uuid.NewString()),
		Type:                   workitem.TypeManual,
		Title:                  "overdue task",
		AssignedToMembershipID: uuid.NewString(),
		AssignedByMembershipID: uuid.NewString(),
		CreatedByMembershipID:  uuid.NewString(),
		DueAt:                  pinnedNow.Add(-time.Hour),
		Now:                    pinnedNow,
	})
	if err != nil {
		t.Fatalf("build work item: %v", err)
	}
	return w
}

func newWorker(repo jobs.OverdueCandidateLister, marker jobs.OverdueMarker, now time.Time) *jobs.OverdueScanWorker {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	return jobs.NewOverdueScanWorker(repo, marker, log, func() time.Time { return now })
}

// TestOverdueScanWorker_OneFailureDoesNotStopTheBatch pins the invariant the
// per-row `log + continue` protects: a single work item that fails to be flagged
// must not cost the rest of the batch its flag, and must not fail the whole run.
func TestOverdueScanWorker_OneFailureDoesNotStopTheBatch(t *testing.T) {
	t.Parallel()
	items := []*workitem.WorkItem{newItem(t), newItem(t), newItem(t)}

	repo := &fakeCandidates{items: items}
	marker := &fakeMarker{failOn: items[1].ID().String()}
	worker := newWorker(repo, marker, pinnedNow)

	if err := worker.Work(t.Context(), nil); err != nil {
		t.Fatalf("Work returned an error for a single failed row: %v", err)
	}

	want := []string{items[0].ID().String(), items[1].ID().String(), items[2].ID().String()}
	if len(marker.handled) != len(want) {
		t.Fatalf("handler saw %d candidates, want %d (a failure must not skip the rest)", len(marker.handled), len(want))
	}
	for i := range want {
		if marker.handled[i] != want[i] {
			t.Errorf("handler order = %v want %v", marker.handled, want)
			break
		}
	}
	if repo.gotLimit != jobs.OverdueScanBatchSize {
		t.Errorf("ListOverdueCandidates limit = %d want %d", repo.gotLimit, jobs.OverdueScanBatchSize)
	}
	if !repo.gotAsOf.Equal(pinnedNow) {
		t.Errorf("ListOverdueCandidates asOf = %v want %v", repo.gotAsOf, pinnedNow)
	}
}

// TestOverdueScanWorker_ListErrorIsTheJobsError: the scan query's own failure is
// the job's, so river retries it. No candidate is flagged.
func TestOverdueScanWorker_ListErrorIsTheJobsError(t *testing.T) {
	t.Parallel()
	repo := &fakeCandidates{err: errors.New("db down")}
	marker := &fakeMarker{}
	worker := newWorker(repo, marker, pinnedNow)

	err := worker.Work(t.Context(), nil)
	if err == nil {
		t.Fatal("Work returned nil for a list failure")
	}
	if !errors.Is(err, repo.err) {
		t.Errorf("Work error = %v want it to wrap %v", err, repo.err)
	}
	if len(marker.handled) != 0 {
		t.Errorf("handler saw %d candidates after a list failure, want 0", len(marker.handled))
	}
}

func TestNewOverdueScanWorker_RequiresArgs(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	now := func() time.Time { return pinnedNow }
	repo := &fakeCandidates{}
	marker := &fakeMarker{}

	for name, build := range map[string]func(){
		"nil repo":   func() { jobs.NewOverdueScanWorker(nil, marker, log, now) },
		"nil marker": func() { jobs.NewOverdueScanWorker(repo, nil, log, now) },
		"nil log":    func() { jobs.NewOverdueScanWorker(repo, marker, nil, now) },
		"nil now":    func() { jobs.NewOverdueScanWorker(repo, marker, log, nil) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if recover() == nil {
					t.Errorf("NewOverdueScanWorker(%s) did not panic", name)
				}
			}()
			build()
		})
	}
}
