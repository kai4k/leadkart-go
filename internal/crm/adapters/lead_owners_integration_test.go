//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.

package adapters_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/crmtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Who holds leads now: a member a lead is assigned to, in this company only; a member with none,
// or holding leads in another company, is not one.
func TestLeadOwners_AreTheCurrentAssignees_OfThisCompany(t *testing.T) {
	ctx := t.Context()
	tid, other := ids.NewV7().String(), ids.NewV7().String()
	rep, idle, elsewhere := ids.NewV7().String(), ids.NewV7().String(), ids.NewV7().String()
	pool := crmRepoFixture(t)
	crmtest.SeedLeads(ctx, t, pool,
		crmtest.Lead{TenantID: tid, Name: "Lead", Phone: "+919800000001", Assignee: rep},
		crmtest.Lead{TenantID: tid, Name: "Lead", Phone: "+919800000002", Assignee: rep},
		crmtest.Lead{TenantID: other, Name: "Lead", Phone: "+919800000003", Assignee: elsewhere},
	)
	sharedPG.GiveBack(t, pgtest.Rows{
		Table: "crm.crm_leads",
		Where: "tenant_id = ANY($1::uuid[])",
		Args:  []any{[]string{tid, other}},
	})
	got, err := adapters.NewLeadOwners(pool, pg.NewTransactor(pool)).Holding(ctx, tenant.ID(tid), []string{rep, idle, elsewhere})
	require.NoError(t, err)
	require.Equal(t, map[string]bool{rep: true}, got)

	none, err := adapters.NewLeadOwners(pool, pg.NewTransactor(pool)).Holding(ctx, tenant.ID(tid), nil)
	require.NoError(t, err)
	require.Empty(t, none, "nobody asked, nothing read")
}
