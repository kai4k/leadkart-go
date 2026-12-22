//go:build integration

// arch-test:raw-sql-reason — drives every value at the status CHECK itself to prove the constraint
// admits three and refuses the rest; the constraint is the subject, so the write must be raw.
//
// SQL-CONTRACT COVERAGE (ADR 0079): the status CHECK of identity.tenant_memberships admits the
// three states of a membership and nothing else.
// arch-test:no-timeout-needed — two single-statement writes on t.Context().
//
// SQL-CONTRACT COVERAGE (ADR 0079): the status CHECK of identity.tenant_memberships admits the
// three states of a membership and nothing else.

package adapters_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
)

func TestMigration_StatusCheckAcceptsLeft(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	tn := seedTenant(t, adapters.NewTenantRepository(pool, tx))
	p := seedPerson(t, adapters.NewPersonRepository(pool, tx), "chk-"+ids.NewV7().String()+"@example.test")
	m, err := membership.New(membership.ID(ids.NewV7().String()), p.ID(), tn.ID(), membership.ID(""), testNow)
	require.NoError(t, err)
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tn.ID().String()))
	require.NoError(t, adapters.NewMembershipRepository(pool, tx).Add(ctx, m))

	setStatus := func(status string) error {
		return tx.WithinTxPgxTenant(ctx, tn.ID().String(), func(ctx context.Context, t pgx.Tx) error {
			_, err := t.Exec(ctx, `UPDATE identity.tenant_memberships SET status = $1 WHERE id = $2`, status, m.ID().String())
			return err
		})
	}
	require.NoError(t, setStatus("left"))
	require.NoError(t, setStatus("inactive"))
	err = setStatus("gone")
	var pgErr *pgconn.PgError
	require.True(t, errors.As(err, &pgErr), "got %v", err)
	require.Equal(t, "23514", pgErr.Code)
	require.Equal(t, "tenant_memberships_status_check", pgErr.ConstraintName)
}
