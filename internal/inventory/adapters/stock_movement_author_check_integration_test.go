//go:build integration

// arch-test:no-timeout-needed — per-test clone database; a handful of short tenant-scoped statements.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	ownerseed "github.com/leadkart/leadkart-go/internal/common/pgtest/ownerseed/db"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// Every stock movement has exactly one author (chk_stock_movements_one_author): a membership or the
// LeadKart staff person of an operator import, never both, never neither (review m9).
func TestStockMovements_ExactlyOneAuthor(t *testing.T) {
	t.Parallel()
	rig := newStockRig(t)
	pool := repoFixture(t)
	pid := rig.product(t, product.Spec{DosageForm: "Tablet"})
	b, err := batch.NewImported(batch.ID(ids.NewV7().String()), pid, rig.tid, rig.actor, uuid.Nil,
		testOrigin(), batch.ImportSpec{BatchNumber: "NB1", ExpiryDate: time.Date(2099, 3, 31, 0, 0, 0, 0, time.UTC)}, fixedNow)
	require.NoError(t, err)
	require.NoError(t, rig.batches.AddMany(rig.ctx, rig.tid, []*batch.Batch{b}))
	insert := func(actor, operator *string) error {
		return pg.NewTransactor(pool).WithinTxPgxTenant(rig.ctx, tenancy.ID(rig.tid), func(ctx context.Context, tx pgx.Tx) error {
			return ownerseed.New(tx).InsertStockMovementWithAuthors(ctx, ownerseed.InsertStockMovementWithAuthorsParams{
				ID: ids.NewV7().String(), BatchID: b.ID().String(), ProductID: pid.String(), TenantID: rig.tid.String(),
				ActorMembershipID: actor, OperatorPersonID: operator})
		})
	}
	member, operator := rig.actor.String(), uuid.NewString()
	for name, author := range map[string][2]*string{
		"both":    {&member, &operator},
		"neither": {nil, nil},
	} {
		err := insert(author[0], author[1])
		var pgErr *pgconn.PgError
		require.ErrorAs(t, err, &pgErr, name)
		require.Equal(t, "chk_stock_movements_one_author", pgErr.ConstraintName, name)
	}
	staff := uuid.NewString()
	require.NoError(t, insert(nil, &staff), "LeadKart staff alone")
}
