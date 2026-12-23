//go:build integration

// arch-test:raw-sql-reason — goose migration test: reads the role's table privileges from the catalog
// across Up, Down and Up of the migration that revokes DELETE, which no typed helper does.
package pg_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/pressly/goose/v3"

	"github.com/leadkart/leadkart-go/internal/common/pg"
)

const identityMfaKeptMigration = 20261220020006

// TestMigration_MfaTablesKept (production lane Task 13): a factor is revoked and a recovery code spent
// or replaced, never deleted. After the migration the application role reads, inserts and updates both
// tables but holds no DELETE; Down gives DELETE back and Up takes it again.
func TestMigration_MfaTablesKept(t *testing.T) {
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
	tables := []string{"identity.mfa_factors", "identity.mfa_recovery_codes", "identity.mfa_challenges", "identity.mfa_attempt_budgets"}
	holdsOn := func(table, priv string) bool {
		t.Helper()
		var ok bool
		if err := db.QueryRowContext(ctx, `SELECT has_table_privilege('leadkart_app', $1, $2)`, table, priv).Scan(&ok); err != nil {
			t.Fatalf("privilege %s on %s: %v", priv, table, err)
		}
		return ok
	}
	holds := func(priv string) bool {
		t.Helper()
		for _, table := range tables {
			if !holdsOn(table, priv) {
				return false
			}
		}
		return true
	}
	kept := func(stage string) {
		t.Helper()
		for _, table := range tables {
			for _, p := range []string{"SELECT", "INSERT", "UPDATE"} {
				if !holdsOn(table, p) {
					t.Errorf("%s: leadkart_app lacks %s on %s", stage, p, table)
				}
			}
			if holdsOn(table, "DELETE") {
				t.Errorf("%s: leadkart_app holds DELETE on %s; a factor or a code is never deleted", stage, table)
			}
		}
	}

	if err := goose.UpToContext(ctx, db, dir, identityMfaKeptMigration); err != nil {
		t.Fatalf("up: %v", err)
	}
	kept("up")
	if err := goose.DownToContext(ctx, db, dir, identityMfaKeptMigration-1); err != nil {
		t.Fatalf("down: %v", err)
	}
	if !holds("DELETE") {
		t.Error("down: DELETE not given back")
	}
	if err := goose.UpToContext(ctx, db, dir, identityMfaKeptMigration); err != nil {
		t.Fatalf("up again: %v", err)
	}
	kept("up again")
}
