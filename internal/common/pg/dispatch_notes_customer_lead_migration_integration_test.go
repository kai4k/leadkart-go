//go:build integration

// arch-test:raw-sql-justified — goose data-migration test: seeds the PRE-migration rows (an order and its consignment note without a customer lead) that no current typed helper can produce, then asserts the filled column.
package pg_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pressly/goose/v3"

	"github.com/leadkart/leadkart-go/internal/common/pg"
)

const notesCustomerLeadMigration = 20261127200003

// TestMigration_DispatchNotesCustomerLead (RG2-I2): every existing note gets its order's customer lead,
// the column is NOT NULL afterwards (a note without a lead is refused), and Down then Up is clean.
func TestMigration_DispatchNotesCustomerLead(t *testing.T) {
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
	if err := goose.UpToContext(ctx, db, dir, notesCustomerLeadMigration-1); err != nil {
		t.Fatalf("up to previous: %v", err)
	}
	at := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	tenantID, actor := uuid.NewString(), uuid.NewString()
	notes := map[string]string{} // note id -> the lead of its order
	for i := range 3 {
		orderID, leadID, noteID := uuid.NewString(), uuid.NewString(), uuid.NewString()
		exec(ctx, t, db, `INSERT INTO orders.orders (id, tenant_id, approved_quotation_id, customer_lead_id, state, created_at, created_by_membership_id, number_seq)
			VALUES ($1, $2, $3, $4, 'packed', $5, $6, $7)`, orderID, tenantID, uuid.NewString(), leadID, at, actor, i+1)
		exec(ctx, t, db, `INSERT INTO dispatch.consignment_notes (id, tenant_id, order_id, status, carrier_name, box_count, weight_grams, created_at, created_by_membership_id)
			VALUES ($1, $2, $3, 'pending', 'Blue Dart', 1, 500, $4, $5)`, noteID, tenantID, orderID, at, actor)
		notes[noteID] = leadID
	}

	if err := goose.UpToContext(ctx, db, dir, notesCustomerLeadMigration); err != nil {
		t.Fatalf("up: %v", err)
	}
	for noteID, want := range notes {
		var got string
		if err := db.QueryRowContext(ctx, `SELECT customer_lead_id::text FROM dispatch.consignment_notes WHERE id = $1`, noteID).Scan(&got); err != nil {
			t.Fatalf("read note %s: %v", noteID, err)
		}
		if got != want {
			t.Fatalf("note %s customer_lead_id = %s, want its order's lead %s", noteID, got, want)
		}
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO dispatch.consignment_notes (id, tenant_id, order_id, status, carrier_name, box_count, weight_grams, created_at, created_by_membership_id)
		VALUES ($1, $2, $3, 'pending', 'Blue Dart', 1, 500, $4, $5)`, uuid.NewString(), tenantID, uuid.NewString(), at, actor); err == nil {
		t.Fatal("a note without a customer lead was accepted; the column must be NOT NULL")
	}

	if err := goose.DownToContext(ctx, db, dir, notesCustomerLeadMigration-1); err != nil {
		t.Fatalf("down: %v", err)
	}
	if err := goose.UpToContext(ctx, db, dir, notesCustomerLeadMigration); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
