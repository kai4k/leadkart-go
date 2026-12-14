//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.
// arch-test:sql-contract — a cancelled payment's money counts in no statement, on real Postgres under RLS.
// arch-test:raw-sql-justified — a cancelled payment has no domain writer yet (apply credit, Task 6), so the
// row is written past the domain, inside the tenant's scope.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

// A cancelled payment keeps its number but its money no longer counts: not in the statement (which must agree
// with the balance) and not in the cash paid that draws the s.40A(3) warning.
func TestCancelledPayment_CountsInNoStatement(t *testing.T) {
	b := newOpeningBooks(t)
	paidOn := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	insert := func(seq int, cancelled bool) string {
		id := ids.NewV7().String()
		onAccount := int64(0)
		if cancelled {
			onAccount = 700000
		}
		cols, vals := "", ""
		if cancelled {
			cols, vals = ", cancelled_at, cancel_reason, cancelled_by_membership_id", ", now(), 'keyed twice', $7"
		}
		require.NoError(t, b.tx.WithinTxPgxTenant(t.Context(), b.tid.String(), func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO purchase.supplier_payments (id, tenant_id, number_seq, supplier_id, amount_paise, method, paid_on,
				on_account_paise, created_at, created_by_membership_id`+cols+`) VALUES ($1, $2, $3, $4, 700000, 'cash', $5, $6, now(), $7`+vals+`)`,
				id, b.tid.String(), seq, b.supplier.String(), paidOn, onAccount, b.actor.String())
			return err
		}))
		return id
	}
	live, cancelled := insert(1, false), insert(2, true)

	cash, err := adapters.PaymentReader{Reader: b.reader}.CashPaidOn(t.Context(), b.tid, b.supplier.String(), paidOn)
	require.NoError(t, err)
	require.Equal(t, int64(700000), cash, "only the live payment's cash counts")

	ledger, err := adapters.StatementReader{Reader: b.reader}.Statement(t.Context(), b.tid, b.supplier.String(), query.Page{PageSize: 50})
	require.NoError(t, err)
	var docs []string
	for _, r := range ledger.Items {
		docs = append(docs, r.DocID)
	}
	require.Equal(t, []string{live}, docs, "the cancelled payment %s is not on the statement", cancelled)
}
