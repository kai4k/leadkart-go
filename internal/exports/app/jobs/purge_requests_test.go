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
	deleted map[uuid.UUID]time.Time
}

func (o *oldRequests) ListTenantsBefore(context.Context, time.Time) ([]uuid.UUID, error) {
	return o.tenants, nil
}

// DeleteBefore fails for the first company.
func (o *oldRequests) DeleteBefore(_ context.Context, id uuid.UUID, before time.Time) error {
	if id == o.tenants[0] {
		return errors.New("locked")
	}
	o.deleted[id] = before
	return nil
}

func TestPurgeRequests_SevenDaysAndOneCompanysFailureStopsNoOther(t *testing.T) {
	t.Parallel()
	o := &oldRequests{tenants: []uuid.UUID{uuid.New(), uuid.New()}, deleted: map[uuid.UUID]time.Time{}}
	w := jobs.NewPurgeWorker(o, func() time.Time { return at }, slog.New(slog.DiscardHandler))

	if err := w.Work(t.Context(), &river.Job[jobs.PurgeJob]{}); err != nil {
		t.Fatalf("Work: %v", err)
	}
	if got := o.deleted[o.tenants[1]]; !got.Equal(at.Add(-7 * 24 * time.Hour)) {
		t.Errorf("cutoff = %v, want seven days before %v", got, at)
	}
}
