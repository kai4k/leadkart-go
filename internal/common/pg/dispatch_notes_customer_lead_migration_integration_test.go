//go:build integration

// arch-test:raw-sql-reason — goose migration test: writes consignment notes straight into the table to prove the column's constraint, which no typed helper can do without the column.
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

const notesCustomerLeadMigration = 20261127200003

// TestMigration_DispatchNotesCustomerLead (RG2-I2, FG-M5): the column is NOT NULL from the start (pre-launch:
// no backfill from Orders' table, a development database holding notes is recreated), a note without a
// lead is refused, one with a lead is accepted, and Down then Up is clean.
func TestMigration_DispatchNotesCustomerLead(t *testing.T) {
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
	if err := goose.UpToContext(ctx, db, dir, notesCustomerLeadMigration-1); err != nil {
		t.Fatalf("up to previous: %v", err)
	}
	at := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	tenantID, actor := uuid.NewString(), uuid.NewString()

	if err := goose.UpToContext(ctx, db, dir, notesCustomerLeadMigration); err != nil {
		t.Fatalf("up: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO dispatch.consignment_notes (id, tenant_id, order_id, status, carrier_name, box_count, weight_grams, created_at, created_by_membership_id)
		VALUES ($1, $2, $3, 'pending', 'Blue Dart', 1, 500, $4, $5)`, uuid.NewString(), tenantID, uuid.NewString(), at, actor); err == nil {
		t.Fatal("a note without a customer lead was accepted; the column must be NOT NULL")
	}
	exec(ctx, t, db, `INSERT INTO dispatch.consignment_notes (id, tenant_id, order_id, customer_lead_id, status, carrier_name, box_count, weight_grams, created_at, created_by_membership_id)
		VALUES ($1, $2, $3, $4, 'pending', 'Blue Dart', 1, 500, $5, $6)`, uuid.NewString(), tenantID, uuid.NewString(), uuid.NewString(), at, actor)
	exec(ctx, t, db, `DELETE FROM dispatch.consignment_notes WHERE tenant_id = $1`, tenantID)

	if err := goose.DownToContext(ctx, db, dir, notesCustomerLeadMigration-1); err != nil {
		t.Fatalf("down: %v", err)
	}
	if err := goose.UpToContext(ctx, db, dir, notesCustomerLeadMigration); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
