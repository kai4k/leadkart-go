//go:build integration

// arch-test:raw-sql-reason — goose migration test: writes leads straight into the table before and after the migration, to prove the conversion of the typed state and the new column's constraint, which no typed helper can do across the two shapes.
package pg_test

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pressly/goose/v3"

	"github.com/leadkart/leadkart-go/internal/common/gststate"
	"github.com/leadkart/leadkart-go/internal/common/pg"
)

const crmLeadStateCodeMigration = 20261203010001

// TestMigration_CrmLeadStateCode (GOR-I1): a lead's typed state becomes a GST state code only where the
// text names a current state exactly (code, alpha code or name, trimmed, any case: gststate.Resolve);
// a misspelling, a retired code or a blank becomes NULL. The migration's list is gststate.Current():
// every current state's name converts to its code. Afterwards the column takes two digits or NULL, and
// Down then Up is clean.
func TestMigration_CrmLeadStateCode(t *testing.T) {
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
	if err := goose.UpToContext(ctx, db, dir, crmLeadStateCodeMigration-1); err != nil {
		t.Fatalf("up to previous: %v", err)
	}
	tenantID := uuid.NewString()
	phone := 0
	insert := func(state string) string {
		t.Helper()
		id := uuid.NewString()
		phone++
		exec(ctx, t, db, `INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, created_at, state)
			VALUES ($1, $2, 'new', 'warm', 'Lead', $3, now(), $4)`, id, tenantID, fmt.Sprintf("+9198%08d", phone), state)
		return id
	}
	want := map[string]*string{} // lead id -> the code it must carry (nil = NULL)
	code := func(c string) *string { return &c }
	for _, s := range gststate.Current() {
		want[insert(s.Name)] = code(s.GSTCode)
	}
	for typed, c := range map[string]*string{
		" maharashtra ": code("27"), "MH": code("27"), "mh": code("27"), "27": code("27"), "Andhra Pradesh": code("37"),
		"Maharastra": nil, "New Delhi": nil, "NCT of Delhi": nil, "Orissa": nil, "Pondicherry": nil, "": nil, "28": nil, "AP": nil, "7": nil,
	} {
		want[insert(typed)] = c
	}

	if err := goose.UpToContext(ctx, db, dir, crmLeadStateCodeMigration); err != nil {
		t.Fatalf("up: %v", err)
	}
	for id, w := range want {
		var got *string
		if err := db.QueryRowContext(ctx, `SELECT state_code FROM crm.crm_leads WHERE id = $1`, id).Scan(&got); err != nil {
			t.Fatalf("read %s: %v", id, err)
		}
		switch {
		case w == nil && got != nil:
			t.Errorf("lead %s: state_code %q, want NULL (no guess)", id, *got)
		case w != nil && (got == nil || *got != *w):
			t.Errorf("lead %s: state_code %v, want %s", id, got, *w)
		}
	}
	if _, err := db.ExecContext(ctx, `UPDATE crm.crm_leads SET state_code = 'MH' WHERE tenant_id = $1`, tenantID); err == nil {
		t.Fatal("state_code took letters; the column takes two digits or NULL")
	}
	exec(ctx, t, db, `DELETE FROM crm.crm_leads WHERE tenant_id = $1`, tenantID)

	if err := goose.DownToContext(ctx, db, dir, crmLeadStateCodeMigration-1); err != nil {
		t.Fatalf("down: %v", err)
	}
	if err := goose.UpToContext(ctx, db, dir, crmLeadStateCodeMigration); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
