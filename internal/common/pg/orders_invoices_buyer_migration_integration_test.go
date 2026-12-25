//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against a database of its own on the permanent test server.
// arch-test:raw-sql-reason — goose schema-migration test: a raw insert is the only way to put an invoice row under
// the Down guard under test.
package pg_test

import (
	"database/sql"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/pressly/goose/v3"

	"github.com/leadkart/leadkart-go/internal/common/pg"
)

const invoiceBuyerSnapshotMigration = 20261231400005

// Dropping the buyer snapshot would destroy who each invoice billed (ADR 0071): the Down runs while no invoice exists and
// refuses once one does. The refusal is run by a role that row-level security binds, so it holds only while the guard
// declares itself platform-wide.
func TestOrdersInvoicesMigration_BuyerSnapshotDownGuard(t *testing.T) {
	t.Parallel()
	db, owner, dir := invoiceBuyerSnapshotDB(t)
	ctx := t.Context()
	if err := goose.DownToContext(ctx, db, dir, invoiceBuyerSnapshotMigration-1); err != nil {
		t.Fatalf("down with no invoice: %v", err)
	}
	if err := goose.UpToContext(ctx, db, dir, invoiceBuyerSnapshotMigration); err != nil {
		t.Fatalf("up again: %v", err)
	}
	replicaExec(ctx, t, db, insertInvoiceBeforeSnapshot, uuid.NewString(), uuid.NewString(), uuid.NewString(), int64(1), uuid.NewString(), nil)
	requireDownRefused(ctx, t, owner, dir, invoiceBuyerSnapshotMigration-1, "invoices exist")
}

// An invoice still uncommitted when the rollback starts is not lost: the Down takes the table lock before it looks.
func TestOrdersInvoicesMigration_BuyerSnapshotDownWaitsForAnIssue(t *testing.T) {
	t.Parallel()
	db, owner, dir := invoiceBuyerSnapshotDB(t)
	ctx := t.Context()
	issue, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = issue.Rollback() }()
	if _, err := issue.ExecContext(ctx, `SET LOCAL session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	if _, err := issue.ExecContext(ctx, insertInvoiceBeforeSnapshot, uuid.NewString(), uuid.NewString(), uuid.NewString(), int64(1), uuid.NewString(), nil); err != nil {
		t.Fatal(err)
	}

	down := make(chan error, 1)
	go func() { down <- goose.DownToContext(ctx, owner, dir, invoiceBuyerSnapshotMigration-1) }()
	for waiting := false; !waiting; {
		select {
		case err := <-down:
			t.Fatalf("down finished while an invoice was uncommitted: %v", err)
		default:
			if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE database = (SELECT oid FROM pg_database WHERE datname = current_database()) AND NOT granted AND relation = 'orders.invoices'::regclass)`).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := issue.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-down; err == nil || !strings.Contains(err.Error(), "invoices exist") {
		t.Fatalf("down: %v; want a refusal naming the invoice committed while it waited", err)
	}
}

// invoiceBuyerSnapshotDB is a database migrated up to the buyer snapshot: db is the superuser, owner a NOSUPERUSER
// NOBYPASSRLS role that owns orders.invoices, so FORCE ROW LEVEL SECURITY applies to what it runs.
func invoiceBuyerSnapshotDB(t *testing.T) (db, owner *sql.DB, dir string) {
	t.Helper()
	database := testDB.EmptyDatabase(t)
	dsn, mig := database.OwnerDSN, database.Name+"_mig"
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := pg.EnsureGooseDialect(); err != nil {
		t.Fatal(err)
	}
	dir = migrationsDir(t)
	if err := goose.UpToContext(t.Context(), db, dir, invoiceBuyerSnapshotMigration); err != nil {
		t.Fatalf("up: %v", err)
	}
	for _, q := range []string{
		`CREATE ROLE ` + mig + ` NOSUPERUSER NOBYPASSRLS LOGIN PASSWORD 'mig'`,
		`ALTER TABLE orders.invoices OWNER TO ` + mig,
		`GRANT USAGE ON SCHEMA orders, app, public TO ` + mig,
		`GRANT ALL ON ALL TABLES IN SCHEMA public TO ` + mig,
		`GRANT ALL ON ALL SEQUENCES IN SCHEMA public TO ` + mig,
	} {
		if _, err := db.ExecContext(t.Context(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(mig, "mig")
	owner, err = sql.Open("pgx", u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = owner.Close() })
	return db, owner, dir
}
