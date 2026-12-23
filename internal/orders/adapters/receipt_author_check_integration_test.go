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

// Every receipt has exactly one author (chk_orders_receipts_one_author): a member or the LeadKart staff person who recorded it
// inside the company's operator scope, never both, never neither (review I5).
func TestReceipts_ExactlyOneAuthor(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	str := func(s string) *string { return &s }
	insert := func(member, operator *string) error {
		return b.tx.WithinTxPgxTenant(b.ctx, tenancy.ID(b.tid), func(ctx context.Context, tx pgx.Tx) error {
			return ownerseed.New(tx).OrdersIZInsertReceiptWithAuthors(ctx, ownerseed.OrdersIZInsertReceiptWithAuthorsParams{
				ID: uuid.NewString(), TenantID: b.tid.String(), NumberSeq: nextDocSeq(), CustomerLeadID: uuid.NewString(),
				MembershipID: member, OperatorPersonID: operator})
		})
	}
	for name, author := range map[string][2]*string{
		"both":    {str(b.actor.String()), str(uuid.NewString())},
		"neither": {nil, nil},
	} {
		err := insert(author[0], author[1])
		var pgErr *pgconn.PgError
		require.ErrorAs(t, err, &pgErr, name)
		require.Equal(t, "chk_orders_receipts_one_author", pgErr.ConstraintName, name)
	}
	require.NoError(t, insert(str(b.actor.String()), nil), "a member alone")
	require.NoError(t, insert(nil, str(uuid.NewString())), "LeadKart staff alone")
}
