package query_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/imports/app/query"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog/importlogtest"
)

var logNow = time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)

func seedImport(log *importlogtest.FakeRepository, tid tenant.ID, id, kind string, updatedAt time.Time, status importlog.Status) {
	log.Seed(importlog.UnmarshalFromDB(tid, importlog.ID(id), kind, "nemo.xlsx",
		importlog.Actor{MembershipID: membership.ID(uuid.NewString())}, updatedAt.Add(-time.Minute), updatedAt, 3, 2, status))
}

func TestGetImport_AnswersTheImportAtTheQueryClock(t *testing.T) {
	t.Parallel()
	tid := tenant.ID(uuid.NewString())
	log := importlogtest.NewFakeRepository()
	idle, fresh := uuid.NewString(), uuid.NewString()
	seedImport(log, tid, idle, "products", logNow.Add(-importlog.StaleAfter-time.Minute), importlog.StatusRunning)
	seedImport(log, tid, fresh, "products", logNow.Add(-time.Minute), importlog.StatusRunning)
	h := query.NewGetImportHandler(log, func() time.Time { return logNow })

	v, err := h.Handle(t.Context(), query.GetImportQuery{TenantID: tid, ID: importlog.ID(idle)})
	require.NoError(t, err)
	require.Equal(t, importlog.StatusStopped, v.Status, "a running import idle past StaleAfter reads stopped")
	require.Equal(t, 3, v.CreatedCount)
	require.Equal(t, 2, v.FailedCount)
	require.Equal(t, "nemo.xlsx", v.FileName)

	v, err = h.Handle(t.Context(), query.GetImportQuery{TenantID: tid, ID: importlog.ID(fresh)})
	require.NoError(t, err)
	require.Equal(t, importlog.StatusRunning, v.Status)
}

func TestGetImport_AnotherCompanysImportIsNotFound(t *testing.T) {
	t.Parallel()
	tid := tenant.ID(uuid.NewString())
	log := importlogtest.NewFakeRepository()
	id := uuid.NewString()
	seedImport(log, tid, id, "products", logNow, importlog.StatusDone)
	h := query.NewGetImportHandler(log, func() time.Time { return logNow })

	_, err := h.Handle(t.Context(), query.GetImportQuery{TenantID: tenant.ID(uuid.NewString()), ID: importlog.ID(id)})
	require.ErrorIs(t, err, query.ErrNotFound)
	_, err = h.Handle(t.Context(), query.GetImportQuery{TenantID: tid, ID: importlog.ID(uuid.NewString())})
	require.ErrorIs(t, err, query.ErrNotFound)
}

func TestGetImport_NeedsItsDependencies(t *testing.T) {
	t.Parallel()
	require.Panics(t, func() { query.NewGetImportHandler(nil, func() time.Time { return logNow }) })
	require.Panics(t, func() { query.NewGetImportHandler(importlogtest.NewFakeRepository(), nil) })
}
