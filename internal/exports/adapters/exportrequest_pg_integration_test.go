//go:build integration

// SQL-CONTRACT COVERAGE for this file (ADR 0062): the export request repository against real Postgres
// under RLS: round trip, missing row, another company, rollback, the outbox row, the pending cap under
// concurrent asks, and the purge's two statements.
//
// arch-test:no-timeout-needed — per-test clone database.
// arch-test:no-synctest — real Postgres round trips.

package adapters_test

import (
	"errors"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/objectstore"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/exports/adapters"
	"github.com/leadkart/leadkart-go/internal/exports/domain/exportrequest"
	"github.com/leadkart/leadkart-go/internal/exports/integrationevents"
)

var at = time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)

func newRequest(t *testing.T, tenant tenancy.ID, member, query string, created time.Time) *exportrequest.ExportRequest {
	t.Helper()
	spec := exportrequest.Spec{Route: "POST /api/v1/things/export", Name: "things", Format: "csv", Query: query}
	e, err := exportrequest.New(exportrequest.ID(uuid.NewString()), tenant, member, spec, []byte(`{"a": 1}`), created)
	require.NoError(t, err)
	return e
}

func TestExportRequestRepository_RoundTripsWithinItsCompany(t *testing.T) {
	t.Parallel()
	pool := sharedPG.Pool(t)
	repo := adapters.NewExportRequestRepository(pg.NewTransactor(pool))
	tenant, other, member := tenancy.ID(uuid.NewString()), tenancy.ID(uuid.NewString()), uuid.NewString()
	e := newRequest(t, tenant, member, "a=1", at)

	id, err := repo.Add(t.Context(), e)
	require.NoError(t, err)
	rows := messagingtest.RowsForTopic(messagingtest.DrainOutbox(t.Context(), t, pool), integrationevents.Topic)
	require.Len(t, rows, 1, "the ask is announced in the same transaction")

	got, err := repo.GetByID(t.Context(), tenant, id)
	require.NoError(t, err)
	assert.Equal(t, e.Spec(), got.Spec())
	assert.Equal(t, member, got.MembershipID())
	assert.JSONEq(t, `{"a": 1}`, string(got.Claims()))
	assert.Equal(t, exportrequest.StatusPending, got.Status())

	boom := errors.New("boom")
	err = repo.UpdateByID(t.Context(), tenant, id, func(r *exportrequest.ExportRequest) error {
		require.NoError(t, r.MarkReady("lost.csv", "lost", 1, at))
		return boom
	})
	require.ErrorIs(t, err, boom)
	require.NoError(t, repo.UpdateByID(t.Context(), tenant, id, func(r *exportrequest.ExportRequest) error {
		return r.MarkReady("things.csv", "key", 3, at)
	}), "the refused update left it pending")
	got, err = repo.GetByID(t.Context(), tenant, id)
	require.NoError(t, err)
	assert.Equal(t, []any{exportrequest.StatusReady, "things.csv", "key", 3}, // arch-test:bare-any-generic — four fields at once
		[]any{got.Status(), got.FileName(), got.ObjectKey(), got.RowCount()}) // arch-test:bare-any-generic — four fields at once
	assert.True(t, at.Equal(got.ReadyAt()))

	for name, ask := range map[string]struct {
		tenant tenancy.ID
		id     exportrequest.ID
	}{"missing": {tenant, exportrequest.ID(uuid.NewString())}, "another company's": {other, id}} {
		_, err := repo.GetByID(t.Context(), ask.tenant, ask.id)
		require.ErrorIs(t, err, exportrequest.ErrNotFound, name)
		err = repo.UpdateByID(t.Context(), ask.tenant, ask.id, func(*exportrequest.ExportRequest) error { return nil })
		require.ErrorIs(t, err, exportrequest.ErrNotFound, name)
	}
}

func TestExportRequestRepository_ConcurrentAsksStopAtTheCap(t *testing.T) {
	t.Parallel()
	repo := adapters.NewExportRequestRepository(pg.NewTransactor(sharedPG.Pool(t)))
	tenant, member := tenancy.ID(uuid.NewString()), uuid.NewString()
	first, err := repo.Add(t.Context(), newRequest(t, tenant, member, "same", at))
	require.NoError(t, err)
	again, err := repo.Add(t.Context(), newRequest(t, tenant, member, "same", at))
	require.NoError(t, err)
	require.Equal(t, first, again, "the same ask joins the pending one")

	asks := make([]*exportrequest.ExportRequest, 3*exportrequest.MaxPending)
	for i := range asks {
		asks[i] = newRequest(t, tenant, member, strconv.Itoa(i), at)
	}
	errs := make([]error, len(asks))
	var wg sync.WaitGroup
	for i, e := range asks {
		wg.Go(func() { _, errs[i] = repo.Add(t.Context(), e) })
	}
	wg.Wait()

	admitted := 0
	for _, err := range errs {
		if err == nil {
			admitted++
			continue
		}
		require.ErrorIs(t, err, exportrequest.ErrPendingLimit)
	}
	assert.Equal(t, exportrequest.MaxPending-1, admitted)
}

func TestExportRequestRepository_PurgeRemovesOnlyTheCompanysOldRows(t *testing.T) {
	t.Parallel()
	tx := pg.NewTransactor(sharedPG.Pool(t))
	repo, files := adapters.NewExportRequestRepository(tx), objectstore.NewPostgres(tx)
	a, b := tenancy.ID(uuid.NewString()), tenancy.ID(uuid.NewString())
	add := func(tenant tenancy.ID, query string, created time.Time) exportrequest.ID {
		id, err := repo.Add(t.Context(), newRequest(t, tenant, uuid.NewString(), query, created))
		require.NoError(t, err)
		return id
	}
	old, young := add(a, "old", at.Add(-time.Hour)), add(a, "young", at.Add(time.Hour))
	othersOld := add(b, "old", at.Add(-time.Hour))
	freshOnly := tenancy.ID(uuid.NewString())
	add(freshOnly, "young", at.Add(time.Hour))

	fileOf := func(id exportrequest.ID) string { return "t/" + a.String() + "/exports/" + id.String() }
	// expired: the row is young, the file has outlived its download time.
	expired := add(a, "expired", at.Add(time.Hour))
	require.NoError(t, repo.UpdateByID(t.Context(), a, expired, func(r *exportrequest.ExportRequest) error {
		return r.MarkReady("things.csv", fileOf(expired), 1, at.Add(-time.Minute))
	}))
	for _, id := range []exportrequest.ID{old, young, expired} {
		require.NoError(t, files.Put(t.Context(), fileOf(id), []byte("x"), "text/csv"))
	}

	tenants, err := repo.ListTenantsBefore(t.Context(), at)
	require.NoError(t, err)
	got := make([]string, len(tenants))
	for i, id := range tenants {
		got[i] = id.String()
	}
	slices.Sort(got)
	want := []string{a.String(), b.String()}
	slices.Sort(want)
	require.Equal(t, want, got)

	require.NoError(t, repo.DeleteBefore(t.Context(), uuid.MustParse(a.String()), at, at))
	_, err = repo.GetByID(t.Context(), a, old)
	require.ErrorIs(t, err, exportrequest.ErrNotFound)
	_, err = repo.GetByID(t.Context(), a, young)
	require.NoError(t, err)
	_, _, err = files.Get(t.Context(), fileOf(old))
	require.ErrorIs(t, err, objectstore.ErrObjectNotFound, "the purged request's file goes with it")
	_, _, err = files.Get(t.Context(), fileOf(young))
	require.NoError(t, err)
	_, _, err = files.Get(t.Context(), fileOf(expired))
	require.ErrorIs(t, err, objectstore.ErrObjectNotFound, "an expired file goes before its row")
	_, err = repo.GetByID(t.Context(), a, expired)
	require.NoError(t, err)
	_, err = repo.GetByID(t.Context(), b, othersOld)
	require.NoError(t, err, "another company's rows stay")
}
