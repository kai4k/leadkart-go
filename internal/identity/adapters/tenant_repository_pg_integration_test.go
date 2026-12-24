//go:build integration

// arch-test:no-timeout-needed — a handful of single-statement queries on t.Context().

package adapters_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// The operator's companies list: status filter, name search, keyset page, status counts, and the
// one-lookup naming of companies by id.
// SQL-contract: the list query's filters and keyset, the status counts and the by-ids names.
func TestTenantRepository_ListPageCountsAndNames(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	repo := adapters.NewTenantRepository(pool, pg.NewTransactor(pool))
	first, second := seedTenant(t, repo), seedTenant(t, repo)
	require.NoError(t, repo.UpdateByID(t.Context(), second.ID(), func(tn *tenant.Tenant) (bool, error) {
		if err := tn.Activate(testNow); err != nil {
			return false, err
		}
		return true, tn.Suspend("test", testNow)
	}))

	list := func(f tenant.PageFilter, before *tenant.Tenant, limit int) []tenancy.ID {
		t.Helper()
		at, id := testNow.AddDate(100, 0, 0), "ffffffff-ffff-ffff-ffff-ffffffffffff"
		if before != nil {
			at, id = before.CreatedAt(), before.ID().String()
		}
		got, err := repo.ListPage(t.Context(), f, at, id, limit)
		require.NoError(t, err)
		out := []tenancy.ID{}
		for _, tn := range got {
			out = append(out, tn.ID())
		}
		return out
	}
	suspended := tenant.StatusSuspended
	require.Equal(t, []tenancy.ID{second.ID()}, list(tenant.PageFilter{Status: &suspended}, nil, 100))
	require.Equal(t, []tenancy.ID{first.ID()}, list(tenant.PageFilter{Query: first.Slug().String()}, nil, 100))
	newest := list(tenant.PageFilter{}, nil, 1)
	require.Len(t, newest, 1)
	last, err := repo.GetByID(t.Context(), newest[0])
	require.NoError(t, err)
	require.NotContains(t, list(tenant.PageFilter{}, last, 100), newest[0], "the next page starts after the cursor")

	counts, err := repo.CountByStatus(t.Context())
	require.NoError(t, err)
	require.GreaterOrEqual(t, counts.Suspended, int64(1))
	require.GreaterOrEqual(t, counts.Pending, int64(1))

	refs, err := adapters.NewCompanyDirectoryPG(pool).Companies(t.Context(), []tenancy.ID{first.ID(), tenancy.ID("0190a000-0000-7000-8000-0000000000ee")})
	require.NoError(t, err)
	require.Len(t, refs, 1, "an unknown company is absent")
	require.Equal(t, first.ID(), refs[0].ID)
	require.Equal(t, first.Slug().String(), refs[0].Slug)
	require.Equal(t, first.DisplayName(), refs[0].DisplayName)
}
