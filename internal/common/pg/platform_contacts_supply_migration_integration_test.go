//go:build integration

// arch-test:raw-sql-reason — goose schema-migration test: the catalogue is the only place the new columns, the check and
// the indexes can be read from.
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
	contactsSupplyMigration     = 20261226010006
	contactsSupplyMigrationPrev = 20261226010005
)

// The supply migration adds the do-not-contact columns with their check, and the three indexes of the console's lists; its
// Down removes them all, and the Up runs again.
func TestMigration_ContactsSupplyAddsTheMarkAndTheListIndexes(t *testing.T) {
	t.Parallel()
	dsn := startPostgres(t)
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
	count := func(q string, args ...any) int {
		t.Helper()
		var n int
		if err := db.QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
			t.Fatalf("count %q: %v", q, err)
		}
		return n
	}
	columns := func() int {
		return count(`SELECT count(*) FROM information_schema.columns WHERE table_schema = 'platform' AND table_name = 'unverified_contacts' AND column_name IN ('do_not_contact', 'dnc_reason', 'dnc_set_at', 'dnc_set_by')`)
	}
	check := func() int {
		return count(`SELECT count(*) FROM pg_constraint WHERE conname = 'unverified_contacts_dnc_check'`)
	}
	indexes := func() int {
		return count(`SELECT count(*) FROM pg_indexes WHERE schemaname = 'platform' AND indexname IN ('idx_uvc_created', 'idx_uvc_callback', 'idx_vc_contact_keyset')`)
	}
	if err := goose.UpToContext(ctx, db, dir, contactsSupplyMigrationPrev); err != nil {
		t.Fatalf("up to previous: %v", err)
	}
	if columns() != 0 || check() != 0 || indexes() != 0 {
		t.Fatalf("before: %d columns, %d check, %d indexes; want none", columns(), check(), indexes())
	}
	if err := goose.UpToContext(ctx, db, dir, contactsSupplyMigration); err != nil {
		t.Fatalf("up: %v", err)
	}
	if columns() != 4 || check() != 1 || indexes() != 3 {
		t.Errorf("after the up: %d columns, %d check, %d indexes; want 4, 1 and 3", columns(), check(), indexes())
	}
	// a mark without its reason is not a mark: the check refuses it
	if _, err := db.ExecContext(ctx, `INSERT INTO platform.unverified_contacts (id, state, contact_name, mobile_e164, pincode, city, district, state_geo,
			has_drug_licence, has_gst, has_pan, business_type, medicine_system, order_value, buy_timeline, created_at, created_by_membership_id, do_not_contact)
		VALUES (gen_random_uuid(), 'new', 'Marked Pharma', '+919811100900', '411001', 'Pune', 'Pune', 'Maharashtra', false, false, false,
		        'PCD', 'Allopathic', 'Upto25000', 'Within15Days', now(), gen_random_uuid(), true)`); err == nil {
		t.Error("a contact marked do-not-contact with no reason was stored; the check must refuse it")
	}
	if err := goose.DownToContext(ctx, db, dir, contactsSupplyMigrationPrev); err != nil {
		t.Fatalf("down: %v", err)
	}
	if columns() != 0 || check() != 0 || indexes() != 0 {
		t.Errorf("after the down: %d columns, %d check, %d indexes; want none", columns(), check(), indexes())
	}
	if err := goose.UpToContext(ctx, db, dir, contactsSupplyMigration); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
