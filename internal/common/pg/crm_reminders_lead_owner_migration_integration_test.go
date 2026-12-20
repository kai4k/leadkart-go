//go:build integration

// arch-test:raw-sql-justified — goose migration test: seeds leads and reminders and reads the migrated column around a
// migration, which no typed helper does.
// arch-test:no-synctest — the migration runs against a real Postgres container, which synctest cannot virtualise.
package pg_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/pressly/goose/v3"

	"github.com/leadkart/leadkart-go/internal/common/pg"
)

const crmRemindersLeadOwnerMigration = 20261221010009

// TestMigration_RemindersLeadOwnerFillsPendingRows (plan W3 lists 3, fix wave 2): the migration that creates the
// lead-owner projection initialises it, so a pending reminder written before it reads as its lead's owner, not as a
// pool reminder. A reminder of an unowned lead stays NULL, and so does one that is no longer pending (the projector
// maintains pending rows only). Down then Up works.
// arch-test:parallel-safe — own database (startPostgres), no process-global state beyond the goose dialect every migration test sets the same way.
func TestMigration_RemindersLeadOwnerFillsPendingRows(t *testing.T) {
	t.Run("as the container superuser", func(t *testing.T) {
		t.Parallel()
		remindersLeadOwnerFills(t, false)
	})
	t.Run("as a table owner without BYPASSRLS", func(t *testing.T) {
		t.Parallel()
		remindersLeadOwnerFills(t, true)
	})
}

// remindersLeadOwnerFills runs the migration either as the superuser or, when ownerRole is set, as a NOSUPERUSER
// NOBYPASSRLS role that owns the tables: both tables are FORCE ROW LEVEL SECURITY, so the fill only reaches rows when
// the migration declares itself platform-wide (review F1: it filled 0 rows without that).
func remindersLeadOwnerFills(t *testing.T, ownerRole bool) {
	var roles []string
	if ownerRole {
		roles = []string{"mig"}
	}
	dsn := startPostgres(t, roles...)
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
	if err := goose.UpToContext(ctx, db, dir, crmRemindersLeadOwnerMigration-1); err != nil {
		t.Fatalf("up to the one before: %v", err)
	}

	var (
		tenant       string
		owner        string
		ownedPending string
		poolPending  string
		ownedDone    string
	)
	if err := db.QueryRowContext(ctx, `SELECT gen_random_uuid()::text, gen_random_uuid()::text`).Scan(&tenant, &owner); err != nil {
		t.Fatalf("ids: %v", err)
	}
	seedLead := func(withOwner bool) string {
		t.Helper()
		var leadID string
		if err := db.QueryRowContext(ctx, `
			INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, assignee_membership_id, created_at)
			VALUES (gen_random_uuid(), $1, 'new', 'warm', 'Seed Lead', '+91' || lpad((floor(random()*9e9))::bigint::text, 10, '9'), CASE WHEN $2 THEN $3::uuid END, now())
			RETURNING id::text`, tenant, withOwner, owner).Scan(&leadID); err != nil {
			t.Fatalf("seed lead: %v", err)
		}
		return leadID
	}
	seedReminder := func(leadID, state string) string {
		t.Helper()
		var id string
		if err := db.QueryRowContext(ctx, `
			INSERT INTO crm.reminders (id, tenant_id, lead_id, assigned_to_membership_id, type, state, due_at, sent_at, marked_sent_by_membership_id, created_at)
			VALUES (gen_random_uuid(), $1, $2, $3, 'manual', $4, now(),
			        CASE WHEN $4 = 'sent' THEN now() END, CASE WHEN $4 = 'sent' THEN $3::uuid END, now())
			RETURNING id::text`, tenant, leadID, owner, state).Scan(&id); err != nil {
			t.Fatalf("seed reminder: %v", err)
		}
		return id
	}
	ownedPending = seedReminder(seedLead(true), "pending")
	poolPending = seedReminder(seedLead(false), "pending")
	ownedDone = seedReminder(seedLead(true), "sent")

	// asOwner moves the single pooled connection to the table owner for the migration steps, and back to the
	// superuser for the seeding and the reads (which are not the thing under test and must see every row).
	asOwner := func(on bool) {
		t.Helper()
		stmt := `RESET ROLE`
		if on {
			stmt = `SET ROLE mig`
		}
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if ownerRole {
		db.SetMaxOpenConns(1)
		for _, q := range []string{
			`CREATE ROLE mig NOSUPERUSER NOBYPASSRLS LOGIN`,
			`ALTER TABLE crm.reminders OWNER TO mig`,
			`ALTER TABLE crm.crm_leads OWNER TO mig`,
			`GRANT USAGE, CREATE ON SCHEMA crm TO mig`,
			`GRANT USAGE ON SCHEMA public TO mig`,
			`GRANT ALL ON ALL TABLES IN SCHEMA public TO mig`,
			`GRANT ALL ON ALL SEQUENCES IN SCHEMA public TO mig`,
		} {
			if _, err := db.ExecContext(ctx, q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
	}
	asOwner(ownerRole)
	if err := goose.UpToContext(ctx, db, dir, crmRemindersLeadOwnerMigration); err != nil {
		t.Fatalf("up: %v", err)
	}
	asOwner(false)
	assertOwners := func(stage string) {
		t.Helper()
		for _, c := range []struct {
			name string
			id   string
			want sql.NullString
		}{
			{"pending reminder of an owned lead", ownedPending, sql.NullString{String: owner, Valid: true}},
			{"pending reminder of an unowned lead", poolPending, sql.NullString{}},
			{"done reminder of an owned lead", ownedDone, sql.NullString{}},
		} {
			var got sql.NullString
			if err := db.QueryRowContext(ctx, `SELECT lead_owner_membership_id::text FROM crm.reminders WHERE id = $1`, c.id).Scan(&got); err != nil {
				t.Fatalf("%s: read %s: %v", stage, c.name, err)
			}
			if got != c.want {
				t.Errorf("%s: %s carries %+v, want %+v", stage, c.name, got, c.want)
			}
		}
	}
	assertOwners("after up")

	asOwner(ownerRole)
	if err := goose.DownToContext(ctx, db, dir, crmRemindersLeadOwnerMigration-1); err != nil {
		t.Fatalf("down: %v", err)
	}
	if err := goose.UpToContext(ctx, db, dir, crmRemindersLeadOwnerMigration); err != nil {
		t.Fatalf("up again: %v", err)
	}
	asOwner(false)
	assertOwners("after down and up")
}
