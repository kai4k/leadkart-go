//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; a few short tenant-scoped txs.
// arch-test:sql-contract — the Home read of CRM (home_facts.sql), run on real Postgres under RLS.

package adapters_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

func TestHomeFacts_Names_AnswersOnlyTheTenantsOwnLeads(t *testing.T) {
	pool := crmRepoFixture(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewCrmLeadRepository(pool, tx)
	facts := adapters.NewHomeFacts(pool, tx)
	mine, other := ids.NewV7(), ids.NewV7()

	seed := func(tenantID, buyer string) string {
		id := ids.NewV7().String()
		snap := newSnapshot(t, ids.NewV7().String(), ids.NewV7().String(), buyer)
		l, err := crmlead.NewFromPurchaseSnapshot(crmlead.ID(id), tenant.ID(tenantID), snap, time.Now().UTC())
		require.NoError(t, err)
		tid := mine
		if tenantID == other.String() {
			tid = other
		}
		require.NoError(t, repo.Add(withTenantCtx(t.Context(), tid), l))
		return id
	}
	own := seed(mine.String(), ids.NewV7().String())
	foreign := seed(other.String(), ids.NewV7().String())

	got, err := facts.Names(t.Context(), tenancy.ID(mine.String()), []string{own, foreign, ids.NewV7().String()})
	require.NoError(t, err)
	require.Len(t, got, 1, "another company's lead and an unknown id are absent")
	require.Equal(t, "Test Pharma Store", got[own].Name)
	require.Equal(t, "Pune", got[own].City)

	none, err := facts.Names(t.Context(), tenancy.ID(mine.String()), nil)
	require.NoError(t, err)
	require.Empty(t, none)
}
