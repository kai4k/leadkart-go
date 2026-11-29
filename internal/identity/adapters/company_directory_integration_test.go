//go:build integration

// arch-test:parallel-safe — fresh companies on the shared pgtest container; every assertion is on the
// ids this test seeded.
// arch-test:no-timeout-needed — each call is a single statement on t.Context() (bounded by the test
// run's own deadline).
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.

package adapters_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// RW3-1: the directory names the companies asked, any status, and leaves out an unknown id.
func TestCompanyDirectoryPG_NamesCompaniesAnyStatusAndSkipsUnknown(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	tenants := adapters.NewTenantRepository(pool, pg.NewTransactor(pool))
	a, b := seedTenant(t, tenants), seedTenant(t, tenants)
	stranger := tenant.ID(ids.NewV7().String())

	got, err := adapters.NewCompanyDirectoryPG(pool).Companies(t.Context(), []tenant.ID{a.ID(), b.ID(), stranger})
	require.NoError(t, err)
	byID := map[tenant.ID][2]string{}
	for _, c := range got {
		byID[c.ID] = [2]string{c.Slug, c.DisplayName}
	}
	require.Equal(t, map[tenant.ID][2]string{
		a.ID(): {a.Slug().String(), "Acme"},
		b.ID(): {b.Slug().String(), "Acme"},
	}, byID)
}
