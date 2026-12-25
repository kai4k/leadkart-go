//go:build integration

// arch-test:raw-sql-reason — goose schema-migration test: the catalogue is the only place the register, the dropped
// contact columns and the lead's follow columns can be read from.
package pg_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/pressly/goose/v3"

	"github.com/leadkart/leadkart-go/internal/common/pg"
)

const (
	dncRegisterMigration     = 20261226010008
	dncRegisterMigrationPrev = 20261226010007
)

// The register migration moves the do-not-contact mark off the contact onto a table keyed by number, and gives the lead
// the version and state it follows; its Down restores the contact columns and refuses while a mark is stored.
func TestMigration_DoNotContactRegisterMovesTheMarkToTheNumber(t *testing.T) {
	t.Parallel()
	dsn := emptyDatabase(t)
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := pg.EnsureGooseDialect(); err != nil {
		t.Fatalf("dialect: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	dir := migrationsDir(t)
	count := func(q string) int {
		t.Helper()
		var n int
		if err := db.QueryRowContext(ctx, q).Scan(&n); err != nil {
			t.Fatalf("count %q: %v", q, err)
		}
		return n
	}
	register := func() int {
		return count(`SELECT count(*) FROM information_schema.tables WHERE table_schema = 'platform' AND table_name = 'do_not_contact_numbers'`)
	}
	contactColumns := func() int {
		return count(`SELECT count(*) FROM information_schema.columns WHERE table_schema = 'platform' AND table_name = 'unverified_contacts' AND column_name IN ('do_not_contact', 'dnc_reason', 'dnc_set_at', 'dnc_set_by')`)
	}
	leadColumns := func() int {
		return count(`SELECT count(*) FROM information_schema.columns WHERE table_schema = 'platform' AND table_name = 'platform_leads' AND column_name IN ('dnc_version', 'dnc_on')`)
	}
	if err := goose.UpToContext(ctx, db, dir, dncRegisterMigrationPrev); err != nil {
		t.Fatalf("up to previous: %v", err)
	}
	if register() != 0 || contactColumns() != 4 || leadColumns() != 0 {
		t.Fatalf("before: register %d, contact columns %d, lead columns %d; want 0, 4, 0", register(), contactColumns(), leadColumns())
	}
	if err := goose.UpToContext(ctx, db, dir, dncRegisterMigration); err != nil {
		t.Fatalf("up: %v", err)
	}
	if register() != 1 || contactColumns() != 0 || leadColumns() != 2 {
		t.Errorf("after the up: register %d, contact columns %d, lead columns %d; want 1, 0, 2", register(), contactColumns(), leadColumns())
	}
	// no delete is granted and the row level security is forced
	if n := count(`SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = 'platform' AND c.relname = 'do_not_contact_numbers' AND c.relrowsecurity AND c.relforcerowsecurity`); n != 1 {
		t.Errorf("register row level security forced = %d; want 1", n)
	}
	if n := count(`SELECT count(*) FROM information_schema.role_table_grants WHERE table_schema = 'platform' AND table_name = 'do_not_contact_numbers' AND privilege_type = 'DELETE' AND grantee = 'leadkart_app'`); n != 0 {
		t.Errorf("DELETE grants on the register = %d; want none", n)
	}
	// a stored mark stops the Down, which would otherwise lose it
	if _, err := db.ExecContext(ctx, `INSERT INTO platform.do_not_contact_numbers (mobile_e164, marked, reason, version, set_by, set_at)
		VALUES ('+919811100902', true, 'asked to stop', 1, gen_random_uuid(), now())`); err != nil {
		t.Fatalf("insert mark: %v", err)
	}
	if err := goose.DownToContext(ctx, db, dir, dncRegisterMigrationPrev); err == nil {
		t.Fatalf("down with a stored mark succeeded; want it refused")
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM platform.do_not_contact_numbers`); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if err := goose.DownToContext(ctx, db, dir, dncRegisterMigrationPrev); err != nil {
		t.Fatalf("down: %v", err)
	}
	if register() != 0 || contactColumns() != 4 || leadColumns() != 0 {
		t.Errorf("after the down: register %d, contact columns %d, lead columns %d; want 0, 4, 0", register(), contactColumns(), leadColumns())
	}
	if err := goose.UpToContext(ctx, db, dir, dncRegisterMigration); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
