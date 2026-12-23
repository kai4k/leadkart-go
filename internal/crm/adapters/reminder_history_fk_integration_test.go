//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/crm/crmtest/seeddb"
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
	q := seeddb.New(owner)
	phone := "+919812345678"
	require.NoError(t, q.InsertSeedLead(ctx, seeddb.InsertSeedLeadParams{
		ID: lead, TenantID: company, Stage: "new", Temperature: "cold", ContactName: "Fk", PhoneE164: &phone, CreatedAt: pgconv.PgRequiredTimestamp(time.Now()),
	}))
	require.NoError(t, q.SeedPendingReminder(ctx, seeddb.SeedPendingReminderParams{ID: rem, TenantID: company, LeadID: lead, Assignee: uuid.NewString()}))

	insert := func(tenant string) error {
		return q.SeedReminderHistory(ctx, seeddb.SeedReminderHistoryParams{TenantID: tenant, ReminderID: rem, LeadID: lead, Who: uuid.NewString()})
	}
	require.NoError(t, insert(company), "the company's own reminder and lead are accepted")
	err = insert(other)
	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr, "another company's tenant id on the row must be refused")
	require.Equal(t, "23503", pgErr.Code, "foreign_key_violation")
}
