//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — seeds leads with chosen assignees, states and source keys in two
// companies as the schema owner; the repository's create paths do not assign, and the read model is what
// is under test.

package adapters_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// The questions other modules ask of CRM's leads answer for the company in the transaction only: a lead of
// another company is not found, its assignee not held, its key not taken.
func TestCrmReaders_UnderRLS(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	tid, other := ids.NewV7().String(), ids.NewV7().String()
	t.Cleanup(func() {
		_, _ = owner.Exec(context.WithoutCancel(ctx), `DELETE FROM crm.crm_leads WHERE tenant_id = ANY($1::uuid[])`, []string{tid, other})
	})
	rep, elsewhere := ids.NewV7().String(), ids.NewV7().String()
	assigned, unassigned, customer, foreign := ids.NewV7().String(), ids.NewV7().String(), ids.NewV7().String(), ids.NewV7().String()
	seed := func(id, tenantID, name, phone, state, assignee, importID, key string) {
		t.Helper()
		_, err := owner.Exec(ctx, `INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, state_code, assignee_membership_id, import_id, source_key, operator_person_id, created_at)
			VALUES ($1, $2, 'new', 'warm', $3, NULLIF($4, ''), NULLIF($5, ''), NULLIF($6, '')::uuid, NULLIF($7, '')::uuid, NULLIF($8, ''), CASE WHEN $7 <> '' THEN gen_random_uuid() END, now())`,
			id, tenantID, name, phone, state, assignee, importID, key)
		require.NoError(t, err)
	}
	seed(assigned, tid, "Assigned Co", "+919800000001", "08", rep, "", "")
	seed(unassigned, tid, "Unassigned Co", "+919800000002", "", "", "", "")
	seed(customer, tid, "Imported Co", "", "27", "", ids.NewV7().String(), "C1")
	seed(foreign, other, "Foreign Co", "+919800000003", "29", elsewhere, ids.NewV7().String(), "C1")

	pool := crmRepoFixture(t)
	reads := adapters.NewLeadReads(pool, pg.NewTransactor(pool))
	company := tenant.ID(tid)

	a, err := reads.AssigneeOf(ctx, company, crmlead.ID(assigned))
	require.NoError(t, err)
	require.Equal(t, rep, a)
	a, err = reads.AssigneeOf(ctx, company, crmlead.ID(unassigned))
	require.NoError(t, err, "an unassigned lead exists")
	require.Empty(t, a)
	_, err = reads.AssigneeOf(ctx, company, crmlead.ID(foreign))
	require.ErrorIs(t, err, query.ErrLeadNotFound, "another company's lead is none of this one's")
	_, err = reads.AssigneeOf(ctx, company, crmlead.ID("not-a-lead-id"))
	require.ErrorIs(t, err, query.ErrLeadNotFound)

	party, err := reads.LeadParty(ctx, company, crmlead.ID(assigned))
	require.NoError(t, err)
	require.Equal(t, "Assigned Co", party.Name)
	require.Equal(t, "08", party.StateCode)
	party, err = reads.LeadParty(ctx, company, crmlead.ID(unassigned))
	require.NoError(t, err)
	require.Empty(t, party.StateCode, "no state recorded answers blank")
	_, err = reads.LeadParty(ctx, company, crmlead.ID(foreign))
	require.ErrorIs(t, err, query.ErrLeadNotFound)

	held, err := reads.IDsAssignedTo(ctx, company, []string{rep, elsewhere})
	require.NoError(t, err)
	require.Equal(t, []string{assigned}, held, "the other company's holder finds nothing here")

	keyed, err := reads.LeadIDsBySourceKeys(ctx, company, []string{"C1", "C2"})
	require.NoError(t, err)
	require.Equal(t, map[string]string{"C1": customer}, keyed, "this company's key, not the other's; a lead without a key is no customer by key")
}
