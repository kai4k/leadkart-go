//go:build integration

// arch-test:raw-sql-reason — goose schema-migration test: raw inserts are the only way to prove an existing lead
// and its purchase carry over, and that the database itself refuses a purchase the domain already refuses.
package pg_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pressly/goose/v3"

	"github.com/leadkart/leadkart-go/internal/common/pg"
)

const (
	leadListingMigration     = 20261226010003
	leadListingMigrationPrev = 20261226010002
)

// The listing migration carries an existing lead and its purchase over (limit from the tier, count from the purchases,
// the purchase confirmed), refuses a second live purchase by one company and accepts a new one after a failed one, and
// its Down and Up run again on the same database.
func TestMigration_LeadListingCarriesLeadsAndPurchasesOver(t *testing.T) {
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
	if err := goose.UpToContext(ctx, db, dir, leadListingMigrationPrev); err != nil {
		t.Fatalf("up to previous: %v", err)
	}
	at := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	contact, lead, tenant := uuid.NewString(), uuid.NewString(), uuid.NewString()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("exec %q: %v", q, err)
		}
	}
	exec(`INSERT INTO platform.unverified_contacts (id, state, contact_name, mobile_e164, pincode, city, district, state_geo, has_drug_licence, has_gst, has_pan, business_type, medicine_system, order_value, buy_timeline, created_at, created_by_membership_id)
		VALUES ($1, 'verified', 'Acme', '+919876543210', '411001', 'Pune', 'Pune', 'Maharashtra', false, false, false, 'PCD', 'Allopathic', 'Upto25000', 'WithinWeek', $2, gen_random_uuid())`, contact, at)
	exec(`INSERT INTO platform.platform_leads (id, source_contact_id, contact_name, mobile_e164, pincode, city, district, state_geo, has_drug_licence, has_gst, has_pan, business_type, medicine_system, order_value, buy_timeline, verified_at, verified_by_membership_id, tier)
		VALUES ($1, $2, 'Acme', '+919876543210', '411001', 'Pune', 'Pune', 'Maharashtra', false, false, false, 'PCD', 'Allopathic', 'Upto25000', 'WithinWeek', $3, gen_random_uuid(), 'standard')`, lead, contact, at)
	exec(`INSERT INTO platform.lead_purchases (id, lead_id, tenant_id, created_by_membership_id, amount_paisa, purchased_at) VALUES ($1, $2, $3, gen_random_uuid(), 0, $4)`,
		uuid.NewString(), lead, tenant, at)

	if err := goose.UpToContext(ctx, db, dir, leadListingMigration); err != nil {
		t.Fatalf("up: %v", err)
	}
	var limit, count int
	var state, mode string
	if err := db.QueryRowContext(ctx, `SELECT sale_limit, purchase_count FROM platform.platform_leads WHERE id = $1`, lead).Scan(&limit, &count); err != nil {
		t.Fatalf("read lead: %v", err)
	}
	if limit != 6 || count != 1 {
		t.Errorf("lead carried over: limit %d count %d, want the standard tier's 6 and 1 purchase", limit, count)
	}
	if err := db.QueryRowContext(ctx, `SELECT state, pricing_mode FROM platform.lead_purchases WHERE lead_id = $1`, lead).Scan(&state, &mode); err != nil || state != "confirmed" {
		t.Errorf("purchase carried over: state %q err %v, want confirmed", state, err)
	}

	// One live purchase per company and lead; a failed one is kept and does not block the next.
	insert := func(st string) error {
		_, err := db.ExecContext(ctx, `INSERT INTO platform.lead_purchases (id, lead_id, tenant_id, created_by_membership_id, purchased_at, state, list_price_paisa)
			VALUES ($1, $2, $3, gen_random_uuid(), $4, $5, 100)`, uuid.NewString(), lead, tenant, at, st)
		return err
	}
	if err := insert("pending"); err == nil {
		t.Error("a second live purchase by the same company was accepted")
	}
	other := uuid.NewString()
	exec(`INSERT INTO platform.lead_purchases (id, lead_id, tenant_id, created_by_membership_id, purchased_at, state, list_price_paisa, failure_code, failed_at)
		VALUES ($1, $2, $3, gen_random_uuid(), $4, 'failed', 100, 'allowance_exhausted', $4)`, uuid.NewString(), lead, other, at)
	exec(`INSERT INTO platform.lead_purchases (id, lead_id, tenant_id, created_by_membership_id, purchased_at, state, list_price_paisa)
		VALUES ($1, $2, $3, gen_random_uuid(), $4, 'pending', 100)`, uuid.NewString(), lead, other, at)

	// the constraints hold the rules: a confirmed purchase carries its time, a pending one no failure code
	for name, q := range map[string]string{
		"a confirmed purchase without its time":  `INSERT INTO platform.lead_purchases (id, lead_id, tenant_id, created_by_membership_id, purchased_at, state, list_price_paisa, amount_paisa, pricing_mode) VALUES (gen_random_uuid(), '` + lead + `', gen_random_uuid(), gen_random_uuid(), now(), 'confirmed', 100, 0, 'complimentary')`,
		"a pending purchase with a failure code": `INSERT INTO platform.lead_purchases (id, lead_id, tenant_id, created_by_membership_id, purchased_at, state, list_price_paisa, failure_code) VALUES (gen_random_uuid(), '` + lead + `', gen_random_uuid(), gen_random_uuid(), now(), 'pending', 100, 'x')`,
	} {
		if _, err := db.ExecContext(ctx, q); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}

	// Up over a database that is already up, with a failed and a pending purchase: the count is what the purchases that
	// hold a slot say (the pending one of `other` and the confirmed one of `tenant`), not the failed one.
	exec(`UPDATE platform.platform_leads SET purchase_count = 0 WHERE id = $1`, lead)
	upAgain(t, ctx, db, dir)
	if err := db.QueryRowContext(ctx, `SELECT purchase_count FROM platform.platform_leads WHERE id = $1`, lead).Scan(&count); err != nil || count != 2 {
		t.Errorf("purchase count after Up again = %d (%v), want 2: the confirmed and the pending, not the failed", count, err)
	}
	// the stored slots left follows the count without being written
	var slots int
	if err := db.QueryRowContext(ctx, `SELECT slots_left FROM platform.platform_leads WHERE id = $1`, lead).Scan(&slots); err != nil || slots != limit-count {
		t.Errorf("slots_left = %d (%v), want sale_limit - purchase_count = %d", slots, err, limit-count)
	}

	// the Down never deletes a purchase: it refuses while a pending or a failed one exists
	err = goose.DownToContext(ctx, db, dir, leadListingMigrationPrev)
	if err == nil || !strings.Contains(err.Error(), "pending or failed lead purchases exist") {
		t.Fatalf("down over pending and failed purchases = %v, want the refusal", err)
	}
	var kept int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM platform.lead_purchases WHERE lead_id = $1`, lead).Scan(&kept); err != nil || kept != 3 {
		t.Errorf("purchases after the refused down = %d (%v), want all 3 kept", kept, err)
	}
	// only when none is left that the old shape cannot hold does the Down run (the test removes them as its owner)
	exec(`DELETE FROM platform.lead_purchases WHERE state <> 'confirmed'`)
	if err := goose.DownToContext(ctx, db, dir, leadListingMigrationPrev); err != nil {
		t.Fatalf("down: %v", err)
	}
	// the Down keeps the confirmed purchase and drops the live-purchase index
	var left, idx int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM platform.lead_purchases WHERE lead_id = $1`, lead).Scan(&left); err != nil || left != 1 {
		t.Errorf("confirmed purchases after the down = %d (%v), want the 1 kept", left, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pg_indexes WHERE schemaname = 'platform' AND indexname = 'uq_lp_lead_tenant_live'`).Scan(&idx); err != nil || idx != 0 {
		t.Errorf("uq_lp_lead_tenant_live after the down: %d rows (%v), want it gone", idx, err)
	}
	if err := goose.UpToContext(ctx, db, dir, leadListingMigration); err != nil {
		t.Fatalf("up again: %v", err)
	}
}

// upAgain runs the migration's Up statements once more on a database that is already up (the grants repair re-runs them).
func upAgain(t *testing.T, ctx context.Context, db *sql.DB, dir string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "20261226010003_platform_lead_listing.sql"))
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}
	up, _, _ := strings.Cut(string(raw), "-- +goose Down")
	if _, err := db.ExecContext(ctx, up); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
