//go:build integration

// arch-test:no-timeout-needed — per-test clone database + pgxpool conn; a handful of short tenant txs.
// arch-test:raw-sql-reason — an RLS proof must bypass the repository: it reads and writes the table with no WHERE clause, as the non-owner app role under each company's tenant scope.

package adapters_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/domain/dispatchrequest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// SQL-contract: row-level security on orders.dispatch_requests under the non-owner app role: no WHERE clause, yet another company's rows are invisible, cannot be written, and cannot be updated.
func TestDispatchRequests_RLSIsolatesCompanies(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewDispatchRequestRepository(pool, tx)
	mine, theirs := tenant.ID(uuid.NewString()), tenant.ID(uuid.NewString())
	actor := membership.ID(uuid.NewString())
	req, err := dispatchrequest.NewStarted(dispatchInput(mine, order.ID(uuid.NewString()), actor))
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), req))

	count := func(tid tenant.ID) (n int) {
		require.NoError(t, tx.WithinTxPgxTenant(t.Context(), tid.String(), func(ctx context.Context, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM orders.dispatch_requests`).Scan(&n)
		}))
		return n
	}
	require.Equal(t, 1, count(mine))
	require.Zero(t, count(theirs), "the other company sees none of my rows")

	// the other company cannot write a row for me
	err = tx.WithinTxPgxTenant(t.Context(), theirs.String(), func(ctx context.Context, tx pgx.Tx) error {
		_, e := tx.Exec(ctx, `INSERT INTO orders.dispatch_requests
			(tenant_id, id, order_id, consignment_note_id, status, items, created_by_membership_id, updated_at)
			VALUES ($1, $2, $3, $4, 'started', '[]', $5, now())`,
			mine.String(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString())
		return e
	})
	require.Error(t, err, "a row for another company violates the insert policy")

	// nor settle my row
	var updated int64
	require.NoError(t, tx.WithinTxPgxTenant(t.Context(), theirs.String(), func(ctx context.Context, tx pgx.Tx) error {
		tag, e := tx.Exec(ctx, `UPDATE orders.dispatch_requests SET updated_at = now() WHERE id = $1`, req.ID().String())
		updated = tag.RowsAffected()
		return e
	}))
	require.Zero(t, updated)

	// and nobody deletes one: there is no delete policy
	var deleted int64
	require.NoError(t, tx.WithinTxPgxTenant(t.Context(), mine.String(), func(ctx context.Context, tx pgx.Tx) error {
		tag, e := tx.Exec(ctx, `DELETE FROM orders.dispatch_requests WHERE id = $1`, req.ID().String())
		deleted = tag.RowsAffected()
		return e
	}))
	require.Zero(t, deleted, "records are never deleted")
}
