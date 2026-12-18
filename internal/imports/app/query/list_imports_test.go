package query_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/imports/app/query"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog/importlogtest"
)

func TestListImports_PagesOneKindNewestFirst(t *testing.T) {
	t.Parallel()
	tid := tenant.ID(uuid.NewString())
	log := importlogtest.NewFakeRepository()
	var products []string // oldest first
	for i := range 5 {
		id := uuid.NewString()
		products = append(products, id)
		seedImport(log, tid, id, "products", logNow.Add(-time.Duration(5-i)*time.Hour), importlog.StatusDone)
	}
	seedImport(log, tid, uuid.NewString(), "suppliers", logNow, importlog.StatusDone)
	seedImport(log, tenant.ID(uuid.NewString()), uuid.NewString(), "products", logNow, importlog.StatusDone)
	h := query.NewListImportsHandler(log, func() time.Time { return logNow })

	first, err := h.Handle(t.Context(), query.ListImportsQuery{TenantID: tid, Kind: "products", PageSize: 2})
	require.NoError(t, err)
	require.True(t, first.HasMore)
	require.Len(t, first.Items, 2)
	require.Equal(t, products[4], first.Items[0].ID, "newest first")
	require.Equal(t, products[3], first.Items[1].ID)

	cur, err := pagination.Decode(first.NextCursor, pagination.BindTenant(pagination.ListImportsImports, tid))
	require.NoError(t, err)
	second, err := h.Handle(t.Context(), query.ListImportsQuery{TenantID: tid, Kind: "products", Cursor: cur, PageSize: 2})
	require.NoError(t, err)
	require.Len(t, second.Items, 2)
	require.Equal(t, products[2], second.Items[0].ID)

	cur, err = pagination.Decode(second.NextCursor, pagination.BindTenant(pagination.ListImportsImports, tid))
	require.NoError(t, err)
	last, err := h.Handle(t.Context(), query.ListImportsQuery{TenantID: tid, Kind: "products", Cursor: cur, PageSize: 2})
	require.NoError(t, err)
	require.False(t, last.HasMore)
	require.Len(t, last.Items, 1)
	require.Equal(t, products[0], last.Items[0].ID)
}

func TestListImports_ReadsStatusAtTheQueryClock(t *testing.T) {
	t.Parallel()
	tid := tenant.ID(uuid.NewString())
	log := importlogtest.NewFakeRepository()
	seedImport(log, tid, uuid.NewString(), "products", logNow.Add(-2*importlog.StaleAfter), importlog.StatusRunning)
	h := query.NewListImportsHandler(log, func() time.Time { return logNow })

	page, err := h.Handle(t.Context(), query.ListImportsQuery{TenantID: tid, Kind: "products"})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.Equal(t, importlog.StatusStopped, page.Items[0].Status)
}

func TestListImports_NeedsItsDependencies(t *testing.T) {
	t.Parallel()
	require.Panics(t, func() { query.NewListImportsHandler(nil, func() time.Time { return logNow }) })
	require.Panics(t, func() { query.NewListImportsHandler(importlogtest.NewFakeRepository(), nil) })
}
