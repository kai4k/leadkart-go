//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against a per-test container whose startup is bounded in startPostgres.
// arch-test:raw-sql-reason — goose schema-migration test: raw inserts are the only way to put invoice rows under the
// issuer CHECK under test.
package pg_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// insertInvoiceBeforeSnapshot fits a schema older than the snapshot blocks; [insertIssuedInvoice] adds them.
const insertInvoiceBeforeSnapshot = `INSERT INTO orders.invoices (id, tenant_id, order_id, number_kind, number_financial_year, number_seq,
	number_display, line_items, tax_lines, subtotal_paise, tax_paise, grand_total_paise, issued_at, issued_by_membership_id,
	terms_days, due_on, company_state_code, place_of_supply, round_off_rule, cgst_paise, sgst_paise, igst_paise, round_off_paise,
	issued_by_operator_person_id, customer_lead_id, buyer_name)
	VALUES ($1, $2, $3, 'invoice', '2026-27', $4::bigint, 'INV/2026-27/' || $4::bigint::text, '[]', '[]', 1000, 0, 1000, now(), $5,
	        30, current_date + 30, '29', '29', false, 0, 0, 0, 0, $6, gen_random_uuid(), 'Buyer')`

var insertIssuedInvoice = strings.NewReplacer(
	"buyer_name)", "buyer_name, seller_gstin, buyer, seller, payment_details, terms)",
	"'Buyer')", "'Buyer', '29ABCDE1234F1Z5', '{}', '{}', '{}', '{}')",
).Replace(insertInvoiceBeforeSnapshot)

// Plan 2 T3 (F9): an invoice names who issued it, exactly one of the member and the LeadKart operator's person
// (migration 20261217010004): both set and neither set are refused (23514 orders_invoices_issuer_check); an operator's
// invoice stores the person with no membership, a member's the membership with no person.
func TestOrdersInvoicesMigration_IssuerPair(t *testing.T) {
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
	seq := int64(0)
	insert := func(ctx context.Context, membership, person any) error {
		seq++
		return ownerErr(ctx, t, db, insertIssuedInvoice, uuid.NewString(), tenant, uuid.NewString(), seq, membership, person)
	}

	requireRefused(t, "both a member and an operator", insert(ctx, uuid.NewString(), uuid.NewString()), "23514", "orders_invoices_issuer_check")
	requireRefused(t, "no issuer", insert(ctx, nil, nil), "23514", "orders_invoices_issuer_check")
	if err := insert(ctx, nil, uuid.NewString()); err != nil {
		t.Errorf("an operator's invoice (person, no membership): %v", err)
	}
	if err := insert(ctx, uuid.NewString(), nil); err != nil {
		t.Errorf("a member's invoice (membership, no person): %v", err)
	}
}
