//go:build integration

// SQL-CONTRACT COVERAGE for this file (ADR 0062): the build job is inserted once per export.
//
// arch-test:no-timeout-needed — per-test clone database.
// arch-test:no-synctest — real Postgres.

package adapters_test

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/jobs"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/exports/adapters"
	exportsjobs "github.com/leadkart/leadkart-go/internal/exports/app/jobs"
	"github.com/leadkart/leadkart-go/internal/exports/domain/exportrequest"
)

// noFiles satisfies the registered worker; nothing here runs a job.
type noFiles struct{}

func (noFiles) PutFile(context.Context, tenancy.ID, exportrequest.ID, string) error { return nil }

func TestBuildEnqueuer_RedeliveryEnqueuesOneJob(t *testing.T) {
	t.Parallel()
	pool := sharedPG.Pool(t)
	owner, err := pgxpool.New(t.Context(), sharedPG.OwnerDSN(t))
	require.NoError(t, err)
	defer owner.Close()
	require.NoError(t, jobs.Migrate(t.Context(), owner))
	require.NoError(t, jobs.GrantApplicationRole(t.Context(), owner))
	workers := river.NewWorkers()
	river.AddWorker(workers, exportsjobs.NewBuildWorker(adapters.NewExportRequestRepository(pg.NewTransactor(pool)), noFiles{}, nil,
		time.Now, slog.New(slog.DiscardHandler)))
	client, err := jobs.NewClient(jobs.Config{Pool: pool, Workers: workers, Logger: slog.New(slog.DiscardHandler)})
	require.NoError(t, err)
	enqueuer := adapters.NewBuildEnqueuer()
	enqueuer.Bind(client)
	tenantID, exportID := uuid.New(), uuid.New()

	for range 2 {
		require.NoError(t, enqueuer.EnqueueBuild(t.Context(), tenantID, exportID))
	}

	listed, err := client.JobList(t.Context(), river.NewJobListParams().Kinds(exportsjobs.BuildJob{}.Kind()).States(rivertype.JobStateAvailable))
	require.NoError(t, err)
	require.Len(t, listed.Jobs, 1)
	require.Equal(t, exportsjobs.QueueBuild, listed.Jobs[0].Queue)
}
