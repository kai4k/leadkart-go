package jobs_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/internal/exports/app/jobs"
)

type oldRequests struct {
	tenants []uuid.UUID
	listed  time.Time
	deleted map[uuid.UUID][2]time.Time // rows, files
}

func (o *oldRequests) ListTenantsBefore(_ context.Context, before time.Time) ([]uuid.UUID, error) {
	o.listed = before
	return o.tenants, nil
}

// DeleteBefore fails for the first company.
func (o *oldRequests) DeleteBefore(_ context.Context, id uuid.UUID, rowsBefore, filesBefore time.Time) error {
	if id == o.tenants[0] {
		return errors.New("locked")
	}
	o.deleted[id] = [2]time.Time{rowsBefore, filesBefore}
	return nil
}

func TestPurgeRequests_FilesADayRowsAWeekAndOneCompanysFailureStopsNoOther(t *testing.T) {
	t.Parallel()
	o := &oldRequests{tenants: []uuid.UUID{uuid.New(), uuid.New()}, deleted: map[uuid.UUID][2]time.Time{}}
	w := jobs.NewPurgeWorker(o, func() time.Time { return at }, slog.New(slog.DiscardHandler))

	if err := w.Work(t.Context(), &river.Job[jobs.PurgeJob]{}); err != nil {
		t.Fatalf("Work: %v", err)
	}
	day, week := at.Add(-24*time.Hour), at.Add(-7*24*time.Hour)
	if !o.listed.Equal(day) {
		t.Errorf("listed companies before %v, want %v: an expired file is due before its row", o.listed, day)
	}
	if got := o.deleted[o.tenants[1]]; !got[0].Equal(week) || !got[1].Equal(day) {
		t.Errorf("cutoffs = rows %v files %v, want %v and %v", got[0], got[1], week, day)
	}
}
