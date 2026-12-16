//go:build integration

// arch-test:no-timeout-needed — every call uses the context of openingMigrationDB, bounded at 6 minutes.
// arch-test:raw-sql-justified — goose schema-migration test: two payments sharing a reference can only be put
// in the table before the unique index exists, by raw inserts.
package pg_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/pressly/goose/v3"
)

const (
	supplierPaymentsUniqueReference = 20261216000001
	beforeSupplierPaymentsReference = 20261215000003
)

// paymentWithReference is the insert of a payment of the fixture's supplier with reference ref.
func (f creditFixture) paymentWithReference(ref string) (string, []any) {
	return `INSERT INTO purchase.supplier_payments (id, tenant_id, number_seq, supplier_id, amount_paise, method, reference,
		paid_on, on_account_paise, created_at, created_by_membership_id)
		VALUES ($1, $2, (SELECT coalesce(max(number_seq), 0) + 1 FROM purchase.supplier_payments), $3, 100, 'neft', $4, '2026-12-16', 100, now(), $5)`,
		[]any{uuid.NewString(), f.tenant, f.supplier, ref, uuid.NewString()}
}

// P1 (owner 2026-12-16): a supplier payment's non-empty reference is unique within its company, as a customer
// payment's is (uq_orders_payments_external_reference): exact, the domain trims it. The Up refuses while the dev data
// already holds a repeat (pre-launch: no backfill; the fix is to re-import the dev data), and runs once it holds none.
func TestPurchaseSupplierPaymentsReferenceMigration_UniqueWithinACompany(t *testing.T) {
	ctx, db, dir := openingMigrationDB(t, beforeSupplierPaymentsReference)
	f, other := newCreditFixture(ctx, t, db), newCreditFixture(ctx, t, db)
	mustInsert := func(f creditFixture, ref string) {
		t.Helper()
		q, args := f.paymentWithReference(ref)
		ownerRow(ctx, t, db, q, args...) // committed
	}
	mustInsert(f, "UTR-1")
	mustInsert(f, "UTR-1")

	err := goose.UpToContext(ctx, db, dir, supplierPaymentsUniqueReference)
	if err == nil || !strings.Contains(err.Error(), "SQLSTATE P0001") || !strings.Contains(err.Error(), "re-import") {
		t.Fatalf("up over a repeated reference: %v, want the guard's refusal naming the fix", err)
	}
	exec(ctx, t, db, `DELETE FROM purchase.supplier_payments`)

	mustInsert(f, "UTR-1")
	mustInsert(f, "")
	mustInsert(f, "")
	if err := goose.UpToContext(ctx, db, dir, supplierPaymentsUniqueReference); err != nil {
		t.Fatalf("up over unique references and repeated empty ones: %v", err)
	}

	q, args := f.paymentWithReference("UTR-1")
	err = ownerErr(ctx, t, db, q, args...) // rolled back
	if err == nil || !strings.Contains(err.Error(), "uq_purchase_supplier_payments_reference") {
		t.Fatalf("a repeat within the company: %v, want uq_purchase_supplier_payments_reference", err)
	}
	mustInsert(f, "")          // an empty reference repeats freely
	mustInsert(f, "utr-1")     // exact, as Orders': another spelling is another reference
	mustInsert(other, "UTR-1") // another company's payment may carry it

	if err := goose.DownToContext(ctx, db, dir, beforeSupplierPaymentsReference); err != nil {
		t.Fatalf("down: %v", err)
	}
	mustInsert(f, "UTR-1")
	exec(ctx, t, db, `DELETE FROM purchase.supplier_payments`)
	if err := goose.UpToContext(ctx, db, dir, supplierPaymentsUniqueReference); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
