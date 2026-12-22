//go:build integration

// arch-test:raw-sql-reason — the author CHECK (chk_orders_receipts_one_author) is the database's own guard behind the domain: receipt.New refuses both authors or neither before any typed repository path reaches SQL, so only a raw INSERT can prove the constraint itself.
//
// arch-test:no-timeout-needed — per-test clone database; a handful of short tenant-scoped statements.

package adapters_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"
)

// Every receipt has exactly one author (chk_orders_receipts_one_author): a member or the LeadKart staff person who recorded it
// inside the company's operator scope, never both, never neither (review I5).
func TestReceipts_ExactlyOneAuthor(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	insert := func(member, operator any) error {
		return b.tx.WithinTxPgxTenant(b.ctx, b.tid.String(), func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO orders.receipts
				(id, tenant_id, number_seq, customer_lead_id, amount_paise, method, reference, received_on, notes, on_account_paise, refunded_paise,
				 earmark, earmark_reason, version, created_at, created_by_membership_id, operator_person_id)
				VALUES ($1, $2, $3, $4, 1000, 'upi', '', current_date, '', 1000, 0, 'none', '', 0, now(), $5, $6)`,
				uuid.NewString(), b.tid.String(), nextDocSeq(), uuid.NewString(), member, operator)
			return err
		})
	}
	for name, author := range map[string][2]any{
		"both":    {b.actor.String(), uuid.NewString()},
		"neither": {nil, nil},
	} {
		err := insert(author[0], author[1])
		var pgErr *pgconn.PgError
		require.ErrorAs(t, err, &pgErr, name)
		require.Equal(t, "chk_orders_receipts_one_author", pgErr.ConstraintName, name)
	}
	require.NoError(t, insert(b.actor.String(), nil), "a member alone")
	require.NoError(t, insert(nil, uuid.NewString()), "LeadKart staff alone")
}
