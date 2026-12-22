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

const identityImpersonationSessionsKeptMigration = 20261220020004

// TestMigration_ImpersonationSessionsKept (production lane Task 12): an impersonation session is ended,
// never deleted. After the migration the application role reads, inserts and updates the table but
// holds no DELETE; Down gives DELETE back and Up takes it again.
func TestMigration_ImpersonationSessionsKept(t *testing.T) {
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
	holds := func(priv string) bool {
		t.Helper()
		var ok bool
		if err := db.QueryRowContext(ctx, `SELECT has_table_privilege('leadkart_app', 'identity.impersonation_sessions', $1)`, priv).Scan(&ok); err != nil {
			t.Fatalf("privilege %s: %v", priv, err)
		}
		return ok
	}
	kept := func(stage string) {
		t.Helper()
		for _, p := range []string{"SELECT", "INSERT", "UPDATE"} {
			if !holds(p) {
				t.Errorf("%s: leadkart_app lacks %s on identity.impersonation_sessions", stage, p)
			}
		}
		if holds("DELETE") {
			t.Errorf("%s: leadkart_app holds DELETE on identity.impersonation_sessions; a session is never deleted", stage)
		}
	}

	if err := goose.UpToContext(ctx, db, dir, identityImpersonationSessionsKeptMigration); err != nil {
		t.Fatalf("up: %v", err)
	}
	kept("up")
	if err := goose.DownToContext(ctx, db, dir, identityImpersonationSessionsKeptMigration-1); err != nil {
		t.Fatalf("down: %v", err)
	}
	if !holds("DELETE") {
		t.Error("down: DELETE not given back")
	}
	if err := goose.UpToContext(ctx, db, dir, identityImpersonationSessionsKeptMigration); err != nil {
		t.Fatalf("up again: %v", err)
	}
	kept("up again")
}
