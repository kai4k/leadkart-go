//go:build integration

// arch-test:no-timeout-needed — every call runs under t.Context against a local database.
// arch-test:no-synctest — real database.
package ports_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/leadkart/leadkart-go/internal/common/jobs"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	exportsadapters "github.com/leadkart/leadkart-go/internal/exports/adapters"
	exportsjobs "github.com/leadkart/leadkart-go/internal/exports/app/jobs"
	"github.com/leadkart/leadkart-go/internal/exports/domain/exportrequest"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
)

// noFiles satisfies the registered worker; nothing here runs a job.
type noFiles struct{}

func (noFiles) PutFile(context.Context, string, string, string) error { return nil }

func TestPurgeRequests_DeletesOnlyRowsOlderThanSevenDays(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	id := r.pending(t, openRoute) // created at far
	tx := hosttest.DepsOf(r.f.Pool, time.Now).Tx
	sweep := func(now time.Time) error {
		w := exportsjobs.NewPurgeWorker(exportsadapters.NewExportRequestRepository(tx), func() time.Time { return now }, slog.New(slog.DiscardHandler))
		if err := w.Work(t.Context(), &river.Job[exportsjobs.PurgeJob]{}); err != nil {
			t.Fatalf("Work: %v", err)
		}
		_, err := r.repo.GetByID(t.Context(), tenancy.ID(r.owner.TenantID), id)
		return err
	}

	if err := sweep(far.Add(exportsjobs.RequestRetention - time.Minute)); err != nil {
		t.Fatalf("younger than 7 days: %v, want kept", err)
	}
	if err := sweep(far.Add(exportsjobs.RequestRetention + time.Minute)); !errors.Is(err, exportrequest.ErrNotFound) {
		t.Fatalf("older than 7 days: %v, want deleted", err)
	}
}

func TestExportRequested_RedeliveryEnqueuesOneJob(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	dsn, found := hosttest.OwnerDSNs.Load(r.f.Pool)
	if !found {
		t.Fatal("no owner DSN for the fixture pool")
	}
	owner, err := pgxpool.New(t.Context(), dsn.(string))
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	defer owner.Close()
	if err := errors.Join(jobs.Migrate(t.Context(), owner), jobs.GrantApplicationRole(t.Context(), owner)); err != nil {
		t.Fatalf("river schema: %v", err)
	}
	workers := river.NewWorkers()
	river.AddWorker(workers, exportsjobs.NewBuildWorker(r.repo, noFiles{}, nil, time.Now, slog.New(slog.DiscardHandler)))
	client, err := jobs.NewClient(jobs.Config{Pool: r.f.Pool, Workers: workers, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	enqueuer := exportsadapters.NewBuildEnqueuer()
	enqueuer.Bind(client)
	tenantID, exportID := uuid.MustParse(r.owner.TenantID), uuid.New()

	for range 2 {
		if err := enqueuer.EnqueueBuild(t.Context(), tenantID, exportID); err != nil {
			t.Fatalf("EnqueueBuild: %v", err)
		}
	}

	listed, err := client.JobList(t.Context(), river.NewJobListParams().Kinds(exportsjobs.BuildJob{}.Kind()).States(rivertype.JobStateAvailable))
	if err != nil {
		t.Fatalf("JobList: %v", err)
	}
	if len(listed.Jobs) != 1 || listed.Jobs[0].Queue != exportsjobs.QueueBuild {
		t.Fatalf("jobs = %d, want one on %s", len(listed.Jobs), exportsjobs.QueueBuild)
	}
}
