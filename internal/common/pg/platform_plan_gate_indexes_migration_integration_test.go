//go:build integration

// arch-test:raw-sql-justified — goose schema-migration test: the catalogue is the only place the new column and the
// indexes can be read from.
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
	planGateIndexesMigration     = 20261222010007
	planGateIndexesMigrationPrev = 20261222010006
)

// The plan-gate migration adds the name-key column (generated, lower-cased) and the four indexes the gates demanded; its
// Down removes them all, and the Up runs again.
func TestMigration_PlanGateIndexesAddTheNameKeyAndTheFilterIndexes(t *testing.T) {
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
	count := func(q string) int {
		t.Helper()
		var n int
		if err := db.QueryRowContext(ctx, q).Scan(&n); err != nil {
			t.Fatalf("count %q: %v", q, err)
		}
		return n
	}
	column := func() int {
		return count(`SELECT count(*) FROM information_schema.columns WHERE table_schema = 'platform' AND table_name IN ('unverified_contacts', 'platform_leads') AND column_name IN ('contact_name_key', 'city_key', 'exclusive_open', 'exclusive_open_ranked')`)
	}
	indexes := func() int {
		return count(`SELECT count(*) FROM pg_indexes WHERE schemaname = 'platform' AND indexname IN ('idx_pl_xopen_verified', 'idx_pl_xopen_price', 'idx_pl_xopen_slots', 'idx_pl_xopen_order_value', 'idx_uvc_name_key', 'idx_uvc_city_created', 'idx_uvc_state_geo_created')`)
	}
	if err := goose.UpToContext(ctx, db, dir, planGateIndexesMigrationPrev); err != nil {
		t.Fatalf("up to previous: %v", err)
	}
	if column() != 0 || indexes() != 0 {
		t.Fatalf("before: %d column, %d indexes; want none", column(), indexes())
	}
	if err := goose.UpToContext(ctx, db, dir, planGateIndexesMigration); err != nil {
		t.Fatalf("up: %v", err)
	}
	if column() != 4 || indexes() != 7 {
		t.Errorf("after the up: %d column, %d indexes; want 4 and 7", column(), indexes())
	}
	// the key follows the name without being written
	if _, err := db.ExecContext(ctx, `INSERT INTO platform.unverified_contacts (id, state, contact_name, mobile_e164, pincode, city, district, state_geo,
			has_drug_licence, has_gst, has_pan, business_type, medicine_system, order_value, buy_timeline, created_at, created_by_membership_id)
		VALUES (gen_random_uuid(), 'new', 'Sharma PHARMA', '+919811100901', '411001', 'Pune', 'Pune', 'Maharashtra', false, false, false,
		        'PCD', 'Allopathic', 'Upto25000', 'Within15Days', now(), gen_random_uuid())`); err != nil {
		t.Fatalf("insert: %v", err)
	}
	var key string
	if err := db.QueryRowContext(ctx, `SELECT contact_name_key FROM platform.unverified_contacts WHERE mobile_e164 = '+919811100901'`).Scan(&key); err != nil || key != "sharma pharma" {
		t.Errorf("name key = %q (%v); want the lower-cased name", key, err)
	}
	var city string
	if err := db.QueryRowContext(ctx, `SELECT city_key FROM platform.unverified_contacts WHERE mobile_e164 = '+919811100901'`).Scan(&city); err != nil || city != "pune" {
		t.Errorf("city key = %q (%v); want the lower-cased city", city, err)
	}
	if err := goose.DownToContext(ctx, db, dir, planGateIndexesMigrationPrev); err != nil {
		t.Fatalf("down: %v", err)
	}
	if column() != 0 || indexes() != 0 {
		t.Errorf("after the down: %d column, %d indexes; want none", column(), indexes())
	}
	if err := goose.UpToContext(ctx, db, dir, planGateIndexesMigration); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
