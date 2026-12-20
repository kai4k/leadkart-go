//go:build integration

// arch-test:raw-sql-justified — goose migration test: seeds a work item of a retired type and reads the
// constraint from the catalog around a migration that must refuse, which no typed helper does.
// arch-test:no-synctest — the migration runs against a real Postgres container; the test waits for its lock request on the database, which synctest cannot virtualise.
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

const tasksWorkItemTypesMigration = 20261221010006

// TestMigration_WorkItemTypesRefusesARetiredTypeRow (plan W3 lists 3, Task 8): a database that still holds a
// callback_reminder or reorder_reminder work item is refused by name; nothing is rewritten or deleted, the
// old constraint stays and the version stays one behind. Without such a row the migration applies.
func TestMigration_WorkItemTypesRefusesARetiredTypeRow(t *testing.T) {
	for _, retired := range []string{"callback_reminder", "reorder_reminder"} {
		t.Run(retired, func(t *testing.T) {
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
			if err := goose.UpToContext(ctx, db, dir, tasksWorkItemTypesMigration-1); err != nil {
				t.Fatalf("up to the one before: %v", err)
			}
			if _, err := db.ExecContext(ctx, `INSERT INTO tasks.work_items
				(id, tenant_id, type, priority, state, title, assigned_to_membership_id, assigned_by_membership_id, due_at, created_at, created_by_membership_id)
				VALUES (gen_random_uuid(), gen_random_uuid(), $1, 'medium', 'pending', 'old row', gen_random_uuid(), gen_random_uuid(), now(), now(), gen_random_uuid())`, retired); err != nil {
				t.Fatalf("seed the old row: %v", err)
			}

			err = goose.UpToContext(ctx, db, dir, tasksWorkItemTypesMigration)
			if err == nil {
				t.Fatal("the migration applied over a retired-type row; it must refuse")
			}
			if !strings.Contains(err.Error(), "1 work items still hold the retired types callback_reminder or reorder_reminder") {
				t.Errorf("the refusal does not name the cause: %v", err)
			}
			var rows int
			if err := db.QueryRowContext(ctx, `SELECT count(*) FROM tasks.work_items WHERE type = $1`, retired).Scan(&rows); err != nil || rows != 1 {
				t.Errorf("the old row must stay untouched: count=%d err=%v", rows, err)
			}
			var def string
			if err := db.QueryRowContext(ctx, `SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conname = 'work_items_type_check'`).Scan(&def); err != nil {
				t.Fatalf("read the constraint: %v", err)
			}
			if !strings.Contains(def, "callback_reminder") {
				t.Errorf("the constraint narrowed despite the refusal: %s", def)
			}

			if _, err := db.ExecContext(ctx, `DELETE FROM tasks.work_items WHERE type = $1`, retired); err != nil {
				t.Fatalf("clear the old row (test setup, not the migration): %v", err)
			}
			if err := goose.UpToContext(ctx, db, dir, tasksWorkItemTypesMigration); err != nil {
				t.Fatalf("up once the table holds no retired row: %v", err)
			}
		})
	}
}

// Fix wave 2 F6: the migration takes its table lock before it counts the retired rows, so a row written while it
// waits for the lock is counted: the refusal that names the cause is the only one. (Counting first would pass, wait,
// and end on the bare constraint error of the ADD.)
// arch-test:parallel-safe — own database (startPostgres), no process-global state beyond the goose dialect every migration test sets the same way.
func TestMigration_WorkItemTypesCountsAfterItHoldsTheLock(t *testing.T) {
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
	if err := goose.UpToContext(ctx, db, dir, tasksWorkItemTypesMigration-1); err != nil {
		t.Fatalf("up to the one before: %v", err)
	}
	writer, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = writer.Rollback() }()
	if _, err := writer.ExecContext(ctx, `INSERT INTO tasks.work_items
		(id, tenant_id, type, priority, state, title, assigned_to_membership_id, assigned_by_membership_id, due_at, created_at, created_by_membership_id)
		VALUES (gen_random_uuid(), gen_random_uuid(), 'callback_reminder', 'medium', 'pending', 'late row', gen_random_uuid(), gen_random_uuid(), now(), now(), gen_random_uuid())`); err != nil {
		t.Fatalf("the late row: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- goose.UpToContext(ctx, db, dir, tasksWorkItemTypesMigration) }()
	// the migration is waiting for the table once a lock request of the work items is not granted
	for waiting := false; !waiting; {
		select {
		case err := <-done:
			t.Fatalf("the migration ended before the writer committed: %v", err)
		case <-time.After(50 * time.Millisecond):
		}
		if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE database = (SELECT oid FROM pg_database WHERE datname = current_database()) AND NOT granted AND relation = 'tasks.work_items'::regclass)`).Scan(&waiting); err != nil {
			t.Fatalf("read the locks: %v", err)
		}
	}
	if err := writer.Commit(); err != nil {
		t.Fatalf("commit the late row: %v", err)
	}
	err = <-done
	if err == nil || !strings.Contains(err.Error(), "1 work items still hold the retired types") {
		t.Fatalf("the late row must be counted by the named refusal, got: %v", err)
	}
}
