package jobs_test

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/app/jobs"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

type fakeExpiringLicences struct {
	rows     []jobs.ExpiringDrugLicence
	from, to time.Time
	emitted  []integrationevents.DrugLicenceExpiringV1
}

func (f *fakeExpiringLicences) ListExpiring(_ context.Context, from, to time.Time) ([]jobs.ExpiringDrugLicence, error) {
	f.from, f.to = from, to
	return f.rows, nil
}

func (f *fakeExpiringLicences) Emit(_ context.Context, evt integrationevents.DrugLicenceExpiringV1) error {
	f.emitted = append(f.emitted, evt)
	return nil
}

func TestDrugLicenceExpiryScan_LastValidDayIsStillSoon(t *testing.T) {
	t.Parallel()
	day := func(d int) time.Time { return time.Date(2026, 6, d, 0, 0, 0, 0, time.UTC) }
	lapsed := jobs.ExpiringDrugLicence{TenantID: uuid.New(), LicenceID: uuid.New(), Number: "A", ValidTo: day(9)}
	lastDay := jobs.ExpiringDrugLicence{TenantID: uuid.New(), LicenceID: uuid.New(), Number: "B", ValidTo: day(10)}
	repo := &fakeExpiringLicences{rows: []jobs.ExpiringDrugLicence{lapsed, lastDay}}
	// 20:00 UTC on the 9th is already the 10th in India.
	now := func() time.Time { return time.Date(2026, 6, 9, 20, 0, 0, 0, time.UTC) }

	w := jobs.NewDrugLicenceExpiryScanWorker(repo, slog.New(slog.NewTextHandler(io.Discard, nil)), now)
	require.NoError(t, w.Work(t.Context(), &river.Job[jobs.DrugLicenceExpiryScanJob]{}))

	require.Equal(t, day(10).AddDate(0, 0, -30), repo.from)
	require.Equal(t, day(10).AddDate(0, 0, 30), repo.to)
	require.Len(t, repo.emitted, 2)
	require.True(t, repo.emitted[0].Expired)
	require.False(t, repo.emitted[1].Expired)
	require.Equal(t, lapsed.LicenceID, repo.emitted[0].LicenceID)
	require.Equal(t, lapsed.TenantID, repo.emitted[0].TenantIDClaim)
}
