//go:build integration

// arch-test:raw-sql-reason — goose migration test: writes source keys straight into the table to prove its kind CHECK, which no typed helper can do across the migration's Down.
package pg_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pressly/goose/v3"

	"github.com/leadkart/leadkart-go/internal/common/pg"
)

const importsKindsWidenedMigration = 20261212000001

// TestMigration_ImportsKindsWidened (conformance L0 fix round 1): the imports CHECK lists allow the
// renamed and new kinds (customers, opening_receivables, opening_payables) beside every kind they
// allowed before; the Down refuses while a row of a widened kind exists, and Down then Up is clean
// once there is none.
func TestMigration_ImportsKindsWidened(t *testing.T) {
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
	if err := goose.UpToContext(ctx, db, dir, importsKindsWidenedMigration-1); err != nil {
		t.Fatalf("up to previous: %v", err)
	}
	tenantID := uuid.NewString()
	claim := func(kind string) error {
		_, err := db.ExecContext(ctx, `INSERT INTO imports.source_keys (tenant_id, kind, source_key, record_id, import_id, created_at, created_by_membership_id)
			VALUES ($1, $2, 'K1', $3, $4, now(), $5)`, tenantID, kind, uuid.NewString(), uuid.NewString(), uuid.NewString())
		return err
	}
	if claim("opening_receivables") == nil {
		t.Fatal("before the migration an opening_receivables key was accepted")
	}

	if err := goose.UpToContext(ctx, db, dir, importsKindsWidenedMigration); err != nil {
		t.Fatalf("up: %v", err)
	}
	for _, kind := range []string{"customers", "opening_receivables", "opening_payables", "suppliers", "opening_bills"} {
		if err := claim(kind); err != nil {
			t.Fatalf("kind %s refused after the migration: %v", kind, err)
		}
	}
	if claim("leads") == nil {
		t.Fatal("a kind that never lands per row (leads) was accepted")
	}
	if err := goose.DownToContext(ctx, db, dir, importsKindsWidenedMigration-1); err == nil {
		t.Fatal("the Down ran while rows of a widened kind exist")
	}

	exec(ctx, t, db, `DELETE FROM imports.source_keys WHERE tenant_id = $1 AND kind IN ('customers','opening_receivables','opening_payables')`, tenantID)
	if err := goose.DownToContext(ctx, db, dir, importsKindsWidenedMigration-1); err != nil {
		t.Fatalf("down: %v", err)
	}
	if err := goose.UpToContext(ctx, db, dir, importsKindsWidenedMigration); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
