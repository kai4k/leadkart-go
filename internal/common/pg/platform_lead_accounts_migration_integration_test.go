//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against a per-test container whose startup is bounded in startPostgres.
// arch-test:raw-sql-reason — goose schema-migration test: raw statements are the only way to put rows under the
// privileges and constraints under test, as the application role.
package pg_test

import (
	"database/sql"
	"testing"

	"github.com/google/uuid"
)

// A company's lead account is never deleted and its ledger is append-only: the application role may insert an entry
// once per purchase, and may neither update nor delete one (ADR 0071; marketplace saga plan, Task 3).
func TestMigration_LeadAccountEntriesAreAppendOnly(t *testing.T) {
	t.Parallel()
	dsn := startPostgres(t)
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	createAppRole(t, db)
	applyMigrations(t, dsn)
	conn := appRoleConn(t, dsn)
	ctx := t.Context()
	if _, err := conn.Exec(ctx, `SELECT set_config('app.is_platform', 'true', false)`); err != nil {
		t.Fatalf("platform scope: %v", err)
	}

	tenant, purchase := uuid.NewString(), uuid.NewString()
	if _, err := conn.Exec(ctx, `INSERT INTO platform.lead_accounts (tenant_id, company_name, company_slug, created_at, updated_at)
		VALUES ($1, 'Acme', 'acme-ledger', now(), now())`, tenant); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	const insertEntry = `INSERT INTO platform.lead_account_entries (id, tenant_id, kind, purchase_id, amount_paisa, list_price_paisa,
		balance_after_paisa, allowance_used_after, at) VALUES ($1, $2, 'complimentary_use', $3, 0, 50000, 0, 1, now())`
	if _, err := conn.Exec(ctx, insertEntry, uuid.NewString(), tenant, purchase); err != nil {
		t.Fatalf("insert entry: %v", err)
	}

	_, err = conn.Exec(ctx, insertEntry, uuid.NewString(), tenant, purchase)
	requireRefused(t, "a second entry for the same purchase", err, "23505", "lead_account_entries_one_answer_per_purchase")

	_, err = conn.Exec(ctx, `INSERT INTO platform.lead_account_entries (id, tenant_id, kind, purchase_id, amount_paisa, list_price_paisa,
		balance_after_paisa, allowance_used_after, at) VALUES ($1, $2, 'complimentary_use', $3, 5, 50000, 0, 1, now())`, uuid.NewString(), tenant, uuid.NewString())
	requireRefused(t, "an amount on an entry that is not a charge", err, "23514", "lead_account_entries_amount_only_on_a_charge")

	for name, stmt := range map[string]string{
		"updating an entry":   `UPDATE platform.lead_account_entries SET amount_paisa = 1`,
		"deleting an entry":   `DELETE FROM platform.lead_account_entries`,
		"deleting an account": `DELETE FROM platform.lead_accounts`,
	} {
		if _, err := conn.Exec(ctx, stmt); err == nil || stateOf(t, err) != "42501" {
			t.Errorf("%s: %v, want SQLSTATE 42501 (permission denied)", name, err)
		}
	}
	if _, err := conn.Exec(ctx, `UPDATE platform.lead_accounts SET balance_paisa = 5 WHERE tenant_id = $1`, tenant); err != nil {
		t.Errorf("updating an account must stay allowed: %v", err)
	}
}
