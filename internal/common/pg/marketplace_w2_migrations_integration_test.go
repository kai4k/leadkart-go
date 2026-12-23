//go:build integration

// arch-test:raw-sql-reason — goose migration test: it inserts one row as the schema owner (RLS and the foreign key are the owner's to
// bypass here) to prove a Down refuses while a business record exists, which no typed helper does.
package pg_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/pressly/goose/v3"

	"github.com/leadkart/leadkart-go/internal/common/pg"
)

const beforeMarketplaceW2Migrations = 20261229010000

// TestMigration_MarketplaceW2DownGuards (review M1): the Down of the purchase-link and verification-consent migrations undoes them while
// they hold nothing, and refuses (rolling forward instead) once a purchase link exists, as the uploads' does (ADR 0071).
func TestMigration_MarketplaceW2DownGuards(t *testing.T) {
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
	createAppRole(t, db)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	dir := migrationsDir(t)
	if err := goose.UpContext(ctx, db, dir); err != nil {
		t.Fatalf("up: %v", err)
	}
	exists := func(q string) bool {
		t.Helper()
		var ok bool
		if err := db.QueryRowContext(ctx, q).Scan(&ok); err != nil {
			t.Fatalf("query: %v", err)
		}
		return ok
	}
	const linksTable = `SELECT to_regclass('crm.lead_purchase_links') IS NOT NULL`
	const consentColumn = `SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = 'platform' AND table_name = 'verification_calls' AND column_name = 'consent_given')`

	// empty: down and up again round trip
	if err := goose.DownToContext(ctx, db, dir, beforeMarketplaceW2Migrations); err != nil {
		t.Fatalf("down while empty: %v", err)
	}
	if exists(linksTable) || exists(consentColumn) {
		t.Fatal("the links table or the consent column survived the down migrations")
	}
	if err := goose.UpContext(ctx, db, dir); err != nil {
		t.Fatalf("up again: %v", err)
	}

	// one purchase link: the down refuses and the table stays
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("conn: %v", err)
	}
	defer conn.Close()
	for _, stmt := range []string{
		`SET session_replication_role = replica`,
		`INSERT INTO crm.lead_purchase_links (purchase_id, tenant_id, lead_id, platform_lead_id, linked_at)
		 VALUES (gen_random_uuid(), gen_random_uuid(), gen_random_uuid(), gen_random_uuid(), now())`,
	} {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}
	err = goose.DownToContext(ctx, db, dir, beforeMarketplaceW2Migrations)
	if err == nil || !strings.Contains(err.Error(), "roll forward") {
		t.Fatalf("down with a purchase link = %v, want the refusal", err)
	}
	if !exists(linksTable) {
		t.Fatal("the refused down dropped the links table")
	}
}

// The Down of the verification-consent migration refuses while a call holds a consent answer (the column is the staff's record of what the
// contact agreed to); the column stays.
func TestMigration_VerificationConsentDownRefusesWhileAnAnswerIsKept(t *testing.T) {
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
	createAppRole(t, db)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	dir := migrationsDir(t)
	if err := goose.UpContext(ctx, db, dir); err != nil {
		t.Fatalf("up: %v", err)
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("conn: %v", err)
	}
	defer conn.Close()
	for _, stmt := range []string{
		`SET session_replication_role = replica`,
		`INSERT INTO platform.verification_calls (id, contact_id, outcome_code, logged_at, logged_by_membership_id, consent_given)
		 VALUES (gen_random_uuid(), gen_random_uuid(), 'no_answer', now(), gen_random_uuid(), true)`,
	} {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}
	err = goose.DownToContext(ctx, db, dir, beforeMarketplaceW2Migrations)
	if err == nil || !strings.Contains(err.Error(), "roll forward") {
		t.Fatalf("down with a consent answer = %v, want the refusal", err)
	}
	var kept bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = 'platform' AND table_name = 'verification_calls' AND column_name = 'consent_given')`).Scan(&kept); err != nil || !kept {
		t.Fatalf("consent_given kept = %v (%v), want it kept", kept, err)
	}
}
