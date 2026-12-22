//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-reason — plants rows that no aggregate can produce (a history row naming another
// company's reminder) to prove the database refuses them.

package adapters_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"
)

// Review G4 final M-10: a reminder-move history row is keyed to its reminder and lead by the SAME
// company, so no row can ever name another company's reminder or lead.
func TestReminderAssignmentHistory_CannotNameAnotherCompanysReminderOrLead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(ctx) })

	company, other, lead, rem := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	_, err = owner.Exec(ctx, `INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, created_at)
		VALUES ($1, $2, 'new', 'cold', 'Fk', '+919812345678', now())`, lead, company)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO crm.reminders (id, tenant_id, lead_id, assigned_to_membership_id, type, state, due_at, created_at)
		VALUES ($1, $2, $3, $4, 'manual', 'pending', now(), now())`, rem, company, lead, uuid.NewString())
	require.NoError(t, err)

	insert := func(tenant string) error {
		_, err := owner.Exec(ctx, `INSERT INTO crm.reminder_assignment_history
			(id, tenant_id, reminder_id, lead_id, previous_assignee_membership_id, assignee_membership_id, assigned_by_membership_id, assigned_at)
			VALUES (gen_random_uuid(), $1, $2, $3, $4, $4, $4, now())`, tenant, rem, lead, uuid.NewString())
		return err
	}
	require.NoError(t, insert(company), "the company's own reminder and lead are accepted")
	err = insert(other)
	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr, "another company's tenant id on the row must be refused")
	require.Equal(t, "23503", pgErr.Code, "foreign_key_violation")
}
