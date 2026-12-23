//go:build integration

// arch-test:no-timeout-needed — per-test clone database; a handful of short tenant-scoped statements.

package adapters_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"

	ownerseed "github.com/leadkart/leadkart-go/internal/common/pgtest/ownerseed/db"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// Every supplier payment has exactly one author (chk_purchase_supplier_payments_one_author): a member or the LeadKart staff person
// who recorded it inside the company's operator scope, never both, never neither (review I5).
func TestSupplierPayments_ExactlyOneAuthor(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	var seq int64 = 7_000
	insert := func(member, operator *string) error {
		seq++
		return b.tx.WithinTxPgxTenant(t.Context(), tenancy.ID(b.tid), func(ctx context.Context, tx pgx.Tx) error {
			return ownerseed.New(tx).InsertSupplierPaymentWithAuthors(ctx, ownerseed.InsertSupplierPaymentWithAuthorsParams{
				ID: uuid.NewString(), TenantID: b.tid.String(), NumberSeq: seq, SupplierID: b.supplier.String(), MemberID: member, OperatorPersonID: operator})
		})
	}
	actor, staff := b.actor.String(), uuid.NewString()
	for name, author := range map[string][2]*string{
		"both":    {&actor, &staff},
		"neither": {nil, nil},
	} {
		err := insert(author[0], author[1])
		var pgErr *pgconn.PgError
		require.ErrorAs(t, err, &pgErr, name)
		require.Equal(t, "chk_purchase_supplier_payments_one_author", pgErr.ConstraintName, name)
	}
	require.NoError(t, insert(&actor, nil), "a member alone")
	require.NoError(t, insert(nil, &staff), "LeadKart staff alone")
}
