//go:build integration

// arch-test:raw-sql-justified — goose schema-migration test: raw inserts are the only way to prove an existing lead
// and its purchase carry over, and that the database itself refuses a purchase the domain already refuses.
package pg_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pressly/goose/v3"

	"github.com/leadkart/leadkart-go/internal/common/pg"
)

const (
	leadListingMigration     = 20261222010003
	leadListingMigrationPrev = 20261222010002
)

// The listing migration carries an existing lead and its purchase over (limit from the tier, count from the purchases,
// the purchase confirmed), refuses a second live purchase by one company and accepts a new one after a failed one, and
// its Down and Up run again on the same database.
func TestMigration_LeadListingCarriesLeadsAndPurchasesOver(t *testing.T) {
	dsn := startPostgres(t)
	db, err := goose.OpenDBWithDriver("pgx", dsn)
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
	insert := func(st, extra string) error {
		_, err := db.ExecContext(ctx, `INSERT INTO platform.lead_purchases (id, lead_id, tenant_id, created_by_membership_id, purchased_at, state, list_price_paisa`+extra+`)
			VALUES ($1, $2, $3, gen_random_uuid(), $4, $5, 100`+valuesFor(extra)+`)`, uuid.NewString(), lead, tenant, at, st)
		return err
	}
	if err := insert("pending", ""); err == nil {
		t.Error("a second live purchase by the same company was accepted")
	}
	other := uuid.NewString()
	exec(`INSERT INTO platform.lead_purchases (id, lead_id, tenant_id, created_by_membership_id, purchased_at, state, list_price_paisa, failure_code, failed_at)
		VALUES ($1, $2, $3, gen_random_uuid(), $4, 'failed', 100, 'allowance_exhausted', $4)`, uuid.NewString(), lead, other, at)
	exec(`INSERT INTO platform.lead_purchases (id, lead_id, tenant_id, created_by_membership_id, purchased_at, state, list_price_paisa)
		VALUES ($1, $2, $3, gen_random_uuid(), $4, 'pending', 100)`, uuid.NewString(), lead, other, at)

	if err := goose.DownToContext(ctx, db, dir, leadListingMigrationPrev); err != nil {
		t.Fatalf("down: %v", err)
	}
	if err := goose.UpToContext(ctx, db, dir, leadListingMigration); err != nil {
		t.Fatalf("up again: %v", err)
	}
}

// valuesFor lists the placeholders of the extra columns of the insert helper (none today).
func valuesFor(extra string) string { return extra }
