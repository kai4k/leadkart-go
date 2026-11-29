//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — seeds three leads with chosen assignees in two companies as the schema
// owner; the repository's create path assigns through the assignment command, which is not under test.

package adapters_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Who holds leads now: a member a lead is assigned to, in this company only; a member with none,
// or holding leads in another company, is not one.
func TestLeadOwners_AreTheCurrentAssignees_OfThisCompany(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	tid, other := ids.NewV7().String(), ids.NewV7().String()
	rep, idle, elsewhere := ids.NewV7().String(), ids.NewV7().String(), ids.NewV7().String()
	t.Cleanup(func() {
		_, _ = owner.Exec(context.WithoutCancel(ctx), `DELETE FROM crm.crm_leads WHERE tenant_id = ANY($1::uuid[])`, []string{tid, other})
	})
	for i, row := range [][2]string{{tid, rep}, {tid, rep}, {other, elsewhere}} {
		_, err := owner.Exec(ctx, `INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, assignee_membership_id, created_at)
			VALUES ($1, $2, 'new', 'warm', 'Lead', '+91980000' || lpad($4::int::text, 4, '0'), $3, now())`, ids.NewV7().String(), row[0], row[1], i)
		require.NoError(t, err)
	}
	pool := crmRepoFixture(t)
	got, err := adapters.NewLeadOwners(pool, pg.NewTransactor(pool)).Holding(ctx, tenant.ID(tid), []string{rep, idle, elsewhere})
	require.NoError(t, err)
	require.Equal(t, map[string]bool{rep: true}, got)

	none, err := adapters.NewLeadOwners(pool, pg.NewTransactor(pool)).Holding(ctx, tenant.ID(tid), nil)
	require.NoError(t, err)
	require.Empty(t, none, "nobody asked, nothing read")
}
