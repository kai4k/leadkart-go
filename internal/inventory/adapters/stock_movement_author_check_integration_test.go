//go:build integration

// arch-test:raw-sql-reason — the author CHECK (chk_stock_movements_one_author) is the database's own guard behind the domain: stockmovement refuses both authors or neither before any typed repository path reaches SQL, so only a raw INSERT can prove the constraint itself.
//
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
	insert := func(actor, operator any) error {
		return pg.NewTransactor(pool).WithinTxPgxTenant(rig.ctx, rig.tid.String(), func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO inventory.stock_movements
				(id, batch_id, product_id, tenant_id, type, quantity, quantity_on_hand_after, reason, actor_membership_id, operator_person_id, occurred_at)
				VALUES ($1, $2, $3, $4, 'inbound', 1, 1, 'Opening stock', $5, $6, now())`,
				ids.NewV7().String(), b.ID().String(), pid.String(), rig.tid.String(), actor, operator)
			return err
		})
	}
	for name, author := range map[string][2]any{
		"both":    {rig.actor.String(), uuid.NewString()},
		"neither": {nil, nil},
	} {
		err := insert(author[0], author[1])
		var pgErr *pgconn.PgError
		require.ErrorAs(t, err, &pgErr, name)
		require.Equal(t, "chk_stock_movements_one_author", pgErr.ConstraintName, name)
	}
	require.NoError(t, insert(nil, uuid.NewString()), "LeadKart staff alone")
}
