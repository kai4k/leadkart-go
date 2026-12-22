//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against a per-test container whose startup is bounded in startPostgres.
// arch-test:raw-sql-reason — goose schema-migration test: raw inserts are the only way to put sales-ledger rows under the
// author CHECK under test.
package pg_test

import (
	"context"
	"database/sql"
	"testing"

	"github.com/google/uuid"
)

const insertSalesLedgerLine = `INSERT INTO orders.sales_ledger (tenant_id, source_id, line_no, kind, seller_membership_id,
	customer_lead_id, product_id, occurred_at, paise, quantity, created_by_membership_id, created_by_operator_person_id)
	VALUES ($1, $2, 0, 'invoice', $3, $4, $5, now(), 1000, 1, $6, $7)`

// Plan 2 T3 fix round (review C1): a sales-ledger line names its author as the invoice does, exactly one of the member
// and the LeadKart operator's person (migration 20261217010005): both set and neither set are refused (23514
// orders_sales_ledger_author_check); an operator's line stores the person with no membership.
func TestOrdersSalesLedgerMigration_AuthorPair(t *testing.T) {
	t.Parallel()
	dsn := startPostgres(t)
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	applyMigrations(t, dsn)
	ctx := t.Context()
	tenant := uuid.NewString()
	insert := func(ctx context.Context, membership, person any) error {
		return ownerErr(ctx, t, db, insertSalesLedgerLine, tenant, uuid.NewString(), uuid.NewString(), uuid.NewString(),
			uuid.NewString(), membership, person)
	}

	requireRefused(t, "both a member and an operator", insert(ctx, uuid.NewString(), uuid.NewString()), "23514", "orders_sales_ledger_author_check")
	requireRefused(t, "no author", insert(ctx, nil, nil), "23514", "orders_sales_ledger_author_check")
	if err := insert(ctx, nil, uuid.NewString()); err != nil {
		t.Errorf("an operator's line (person, no membership): %v", err)
	}
	if err := insert(ctx, uuid.NewString(), nil); err != nil {
		t.Errorf("a member's line (membership, no person): %v", err)
	}
}
