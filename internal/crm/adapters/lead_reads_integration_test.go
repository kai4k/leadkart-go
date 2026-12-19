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

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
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
		_, err := owner.Exec(ctx, `INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, state_code, assignee_membership_id, import_id, source_key, import_kind, operator_person_id, created_at)
			VALUES ($1, $2, 'new', 'warm', $3, NULLIF($4, ''), NULLIF($5, ''), NULLIF($6, '')::uuid, NULLIF($7, '')::uuid, NULLIF($8, ''), CASE WHEN $7 <> '' THEN 'customers' END, CASE WHEN $7 <> '' THEN gen_random_uuid() END, now())`,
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
	_, err = owner.Exec(ctx, `UPDATE crm.crm_leads SET contact_person = 'Ravi', address_line1 = 'Shop 4', address_line2 = 'MG Road', city = 'Pune',
		district = 'Pune', pincode = '411001', gstin = '27AAPFU0939F1ZV', drug_licence_numbers = '20B-1',
		extra_profile = '{"email":"a@sharma.test","pan_number":"AAPFU0939F"}' WHERE id = $1`, customer)
	require.NoError(t, err)
	party, err = reads.LeadParty(ctx, company, crmlead.ID(customer))
	require.NoError(t, err)
	require.Equal(t, query.LeadParty{
		Name: "Imported Co", ContactPerson: "Ravi", Email: "a@sharma.test", AddressLine1: "Shop 4", AddressLine2: "MG Road",
		City: "Pune", District: "Pune", StateCode: "27", Pincode: "411001", GSTIN: "27AAPFU0939F1ZV", PAN: "AAPFU0939F",
		DrugLicenceNumbers: "20B-1",
	}, party, "an imported customer has no phone")
	_, err = reads.LeadParty(ctx, company, crmlead.ID(foreign))
	require.ErrorIs(t, err, query.ErrLeadNotFound)

	held, err := reads.IDsAssignedTo(ctx, company, []string{rep, elsewhere})
	require.NoError(t, err)
	require.Equal(t, []string{assigned}, held, "the other company's holder finds nothing here")

	keyed, err := reads.LeadIDsBySourceKeys(ctx, company, []string{"C1", "C2"})
	require.NoError(t, err)
	require.Equal(t, map[string]string{"C1": customer}, keyed, "this company's key, not the other's; a lead without a key is no customer by key")
}

// Row-level security, not the queries' tenant predicate, keeps another company's leads out: inside company
// B's session the shipped reads, asked with company A's tenant id and A's lead, member and key, find
// nothing, and an insert of A's tenant id is refused (42501). B's own session sees B's own row, so the empty
// answers are the policy's and not an empty table's.
func TestCrmReaders_RowLevelSecurityConfinesACompany(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	a, b := ids.NewV7().String(), ids.NewV7().String()
	t.Cleanup(func() {
		_, _ = owner.Exec(context.WithoutCancel(ctx), `DELETE FROM crm.crm_leads WHERE tenant_id = ANY($1::uuid[])`, []string{a, b})
	})
	memberA, memberB := ids.NewV7().String(), ids.NewV7().String()
	leadA, leadB := ids.NewV7().String(), ids.NewV7().String()
	for _, s := range []struct{ id, tid, member, key string }{{leadA, a, memberA, "KA"}, {leadB, b, memberB, "KB"}} {
		_, err := owner.Exec(ctx, `INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, assignee_membership_id, import_id, source_key, import_kind, operator_person_id, created_at)
			VALUES ($1, $2, 'new', 'warm', 'Co', $3, gen_random_uuid(), $4, 'customers', gen_random_uuid(), now())`, s.id, s.tid, s.member, s.key)
		require.NoError(t, err)
	}
	pool := crmRepoFixture(t)
	tx := pg.NewTransactor(pool)
	uuidOf := func(s string) pgtype.UUID {
		var u pgtype.UUID
		require.NoError(t, u.Scan(s))
		return u
	}

	err = tx.WithinTxPgxTenant(ctx, b, func(ctx context.Context, q pgx.Tx) error {
		qs := db.New(pool).WithTx(q)
		own, qerr := qs.GetCrmLeadAssignee(ctx, db.GetCrmLeadAssigneeParams{TenantID: uuidOf(b), LeadID: uuidOf(leadB)})
		require.NoError(t, qerr)
		require.Equal(t, memberB, uuid.UUID(own.Bytes).String(), "B's session sees B's own lead")
		keyed, qerr := qs.ListCrmLeadIDsBySourceKeys(ctx, db.ListCrmLeadIDsBySourceKeysParams{TenantID: uuidOf(b), ImportKind: "customers", Keys: []string{"KB"}})
		require.NoError(t, qerr)
		require.Len(t, keyed, 1)

		_, qerr = qs.GetCrmLeadAssignee(ctx, db.GetCrmLeadAssigneeParams{TenantID: uuidOf(a), LeadID: uuidOf(leadA)})
		require.ErrorIs(t, qerr, pgx.ErrNoRows, "A's lead is invisible to B's session")
		_, qerr = qs.GetCrmLeadParty(ctx, db.GetCrmLeadPartyParams{TenantID: uuidOf(a), LeadID: uuidOf(leadA)})
		require.ErrorIs(t, qerr, pgx.ErrNoRows)
		held, qerr := qs.ListCrmLeadIDsAssignedTo(ctx, db.ListCrmLeadIDsAssignedToParams{TenantID: uuidOf(a), MemberIds: []pgtype.UUID{uuidOf(memberA)}})
		require.NoError(t, qerr)
		require.Empty(t, held)
		keyed, qerr = qs.ListCrmLeadIDsBySourceKeys(ctx, db.ListCrmLeadIDsBySourceKeysParams{TenantID: uuidOf(a), ImportKind: "customers", Keys: []string{"KA"}})
		require.NoError(t, qerr)
		require.Empty(t, keyed)
		return nil
	})
	require.NoError(t, err)

	err = tx.WithinTxPgxTenant(ctx, b, func(ctx context.Context, q pgx.Tx) error {
		_, qerr := q.Exec(ctx, `INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, created_at)
			VALUES ($1, $2, 'new', 'warm', 'Intruder', now())`, ids.NewV7().String(), a)
		return qerr
	})
	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr)
	require.Equal(t, "42501", pgErr.Code, "an insert of another company's tenant id violates the policy")
}
