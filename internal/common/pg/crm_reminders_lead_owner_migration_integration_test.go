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
// arch-test:parallel-safe — own testcontainer (startPostgres), no process-global state beyond the goose dialect every migration test sets the same way.
func TestMigration_RemindersLeadOwnerFillsPendingRows(t *testing.T) {
	t.Parallel()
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

	if err := goose.UpToContext(ctx, db, dir, crmRemindersLeadOwnerMigration); err != nil {
		t.Fatalf("up: %v", err)
	}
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

	if err := goose.DownToContext(ctx, db, dir, crmRemindersLeadOwnerMigration-1); err != nil {
		t.Fatalf("down: %v", err)
	}
	if err := goose.UpToContext(ctx, db, dir, crmRemindersLeadOwnerMigration); err != nil {
		t.Fatalf("up again: %v", err)
	}
	assertOwners("after down and up")
}
