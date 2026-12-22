//go:build integration

// arch-test:raw-sql-reason — the author CHECK (chk_purchase_supplier_payments_one_author) is the database's own guard behind the domain: payment.New refuses both authors or neither before any typed repository path reaches SQL, so only a raw INSERT can prove the constraint itself.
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

// Every supplier payment has exactly one author (chk_purchase_supplier_payments_one_author): a member or the LeadKart staff person
// who recorded it inside the company's operator scope, never both, never neither (review I5).
func TestSupplierPayments_ExactlyOneAuthor(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	var seq int64 = 7_000
	insert := func(member, operator any) error {
		seq++
		return b.tx.WithinTxPgxTenant(t.Context(), b.tid.String(), func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO purchase.supplier_payments
				(id, tenant_id, number_seq, supplier_id, amount_paise, method, reference, paid_on, on_account_paise, created_at, created_by_membership_id, operator_person_id)
				VALUES ($1, $2, $3, $4, 1000, 'neft', '', current_date, 1000, now(), $5, $6)`,
				uuid.NewString(), b.tid.String(), seq, b.supplier.String(), member, operator)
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
		require.Equal(t, "chk_purchase_supplier_payments_one_author", pgErr.ConstraintName, name)
	}
	require.NoError(t, insert(b.actor.String(), nil), "a member alone")
	require.NoError(t, insert(nil, uuid.NewString()), "LeadKart staff alone")
}
