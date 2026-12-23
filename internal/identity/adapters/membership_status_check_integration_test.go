//go:build integration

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

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
)

func TestMigration_StatusCheckAcceptsLeft(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	tn := seedTenant(t, adapters.NewTenantRepository(pool, tx))
	p := seedPerson(t, adapters.NewPersonRepository(pool, tx), "chk-"+ids.NewV7().String()+"@example.test")
	m, err := membership.New(memberid.ID(ids.NewV7().String()), p.ID(), tn.ID(), memberid.ID(""), testNow)
	require.NoError(t, err)
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tn.ID().String()))
	require.NoError(t, adapters.NewMembershipRepository(pool, tx).Add(ctx, m))

	setStatus := func(status string) error {
		return tx.WithinTxPgxTenant(ctx, tenancy.ID(tn.ID()), func(ctx context.Context, t pgx.Tx) error {
			return db.New(t).UpdateMembershipStatus(ctx, db.UpdateMembershipStatusParams{ID: pgconv.PgUUID(uuid.MustParse(m.ID().String())), Status: status})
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
