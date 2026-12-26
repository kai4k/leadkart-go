package main

import (
	"context"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"testing"
	"unsafe"

	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/internal/common/idempotency"
	"github.com/leadkart/leadkart-go/internal/common/jobs"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	crmjobs "github.com/leadkart/leadkart-go/internal/crm/app/jobs"
)

// scheduledKinds runs each periodic job's constructor and returns the kinds it inserts. river exports no
// accessor, so the field is read directly: a river change that renames it panics here, never passes.
func scheduledKinds(periodics []*river.PeriodicJob) []string {
	var kinds []string
	for _, p := range periodics {
		f := reflect.ValueOf(p).Elem().FieldByName("constructorFunc")
		build := reflect.NewAt(f.Type(), unsafe.Pointer(f.UnsafeAddr())).Elem().Interface().(river.PeriodicJobConstructor)
		args, _ := build()
		kinds = append(kinds, args.Kind())
	}
	return kinds
}

type stubWorker[T river.JobArgs] struct{ river.WorkerDefaults[T] }

func (*stubWorker[T]) Work(context.Context, *river.Job[T]) error { return nil }

// wantScheduledWorker fails unless T's kind is scheduled and a worker of it is in the set.
func wantScheduledWorker[T river.JobArgs](t *testing.T, workers *river.Workers, scheduled []string) {
	t.Helper()
	var args T
	if !slices.Contains(scheduled, args.Kind()) {
		t.Errorf("%s is not scheduled", args.Kind())
	}
	if river.AddWorkerSafely(workers, &stubWorker[T]{}) == nil {
		t.Errorf("%s has no worker in the set", args.Kind())
	}
}

// Without the scan no reminder_due notice is ever raised; its worker is read in wire_router_test.go.
func TestWiring_TheDueScanIsScheduled(t *testing.T) {
	t.Parallel()
	modules, _ := wiredModulesOn(t, river.NewWorkers())
	var periodics []*river.PeriodicJob
	for _, m := range modules {
		periodics = append(periodics, m.periodics...)
	}
	n := 0
	for _, kind := range scheduledKinds(periodics) {
		if kind == (crmjobs.ReminderDueScanJob{}).Kind() {
			n++
		}
	}
	if n != 1 {
		t.Errorf("the due scan is scheduled %d times, want once", n)
	}
}

// An unregistered or unscheduled job fails silently: tables grow, timed-out dead letters wait for a person.
func TestWiring_ThePurgesAndTheDeadLetterReplayAreWorkersAndScheduled(t *testing.T) {
	t.Parallel()
	workers := river.NewWorkers()
	modules, deps := wiredModulesOn(t, workers)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	periodics, err := registerHostJobs(workers, messaging.NewDeadLetterReplayer(deps.Pool, log, nil), idempotency.NewPostgresStore(deps.Pool), log)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range modules {
		periodics = append(periodics, m.periodics...)
	}
	scheduled := scheduledKinds(periodics)
	wantScheduledWorker[jobs.RetentionPurgeJob](t, workers, scheduled)
	wantScheduledWorker[jobs.DeadLetterReplayJob](t, workers, scheduled)
	wantScheduledWorker[jobs.IdempotencyPurgeJob](t, workers, scheduled)
}
