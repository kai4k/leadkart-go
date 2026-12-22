//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against a per-test container whose startup is bounded in startPostgres.
// arch-test:raw-sql-reason — goose schema-migration test: raw inserts and statements are the only way to put rows under the
// constraints and the privileges under test.
package pg_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const insertLeadNote = `INSERT INTO crm.lead_notes (id, tenant_id, lead_id, body, created_by_membership_id, by_name, import_id, source_key, created_at)
	VALUES ($1, $2, $3, $4, $5, $6, $7, $8, now())`

// A note on a lead is written once and kept (ADR 0071): for the application role UPDATE and DELETE are 42501
// (migration 20261225010002), TRUNCATE too; the body is 1 to 2000 characters; an import and its source key come
// together and name one note; the lead exists in the same company.
func TestCrmLeadNotesMigration_AppendOnly(t *testing.T) {
	t.Parallel()
	ctx, db, conn := receiptsDB(t)
	tenant, lead, by, note := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	ownerRow(ctx, t, db, `INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, created_at)
		VALUES ($1, $2, 'new', 'warm', 'A lead', '+919800000001', now())`, lead, tenant)
	imp := uuid.NewString()
	ownerRow(ctx, t, db, insertLeadNote, note, tenant, lead, "first", by, "", nil, nil)
	ownerRow(ctx, t, db, insertLeadNote, uuid.NewString(), tenant, lead, "imported", by, "Asha", imp, "L-1")

	for _, c := range []struct {
		name, want, constraint string
		args                   []any
	}{
		{"an empty body", "23514", "lead_notes_body_check", []any{uuid.NewString(), tenant, lead, "", by, "", nil, nil}},
		{"a body of 2001 characters", "23514", "lead_notes_body_check", []any{uuid.NewString(), tenant, lead, strings.Repeat("a", 2001), by, "", nil, nil}},
		{"an import without its key", "23514", "chk_lead_notes_import_pair", []any{uuid.NewString(), tenant, lead, "x", by, "", imp, nil}},
		{"a key without its import", "23514", "chk_lead_notes_import_pair", []any{uuid.NewString(), tenant, lead, "x", by, "", nil, "L-9"}},
		{"the same workbook row twice", "23505", "uq_lead_notes_import_source", []any{uuid.NewString(), tenant, lead, "again", by, "", imp, "L-1"}},
		{"a note of no lead", "23503", "fk_lead_notes_lead", []any{uuid.NewString(), tenant, uuid.NewString(), "x", by, "", nil, nil}},
	} {
		requireRefused(t, c.name, appInsertErr(ctx, t, conn, tenant, c.args), c.want, c.constraint)
	}
	// a company's note cannot hang on another company's lead: its own policy lets it write, the key refuses
	other := uuid.NewString()
	requireRefused(t, "a note on another company's lead", appInsertErr(ctx, t, conn, other, []any{uuid.NewString(), other, lead, "x", by, "", nil, nil}), "23503", "fk_lead_notes_lead")
	// the same key under another import is another note
	if got, msg := appStatementState(ctx, t, conn, tenant, insertLeadNote, uuid.NewString(), tenant, lead, "x", by, "", uuid.NewString(), "L-1"); got != "" {
		t.Errorf("the same source key under another import: SQLSTATE %q (%s), want it accepted", got, msg)
	}
	for _, c := range []struct{ name, q string }{
		{"UPDATE as the role", `UPDATE crm.lead_notes SET body = 'edited' WHERE id = $1`},
		{"DELETE as the role", `DELETE FROM crm.lead_notes WHERE id = $1`},
	} {
		if got, msg := appStatementState(ctx, t, conn, tenant, c.q, note); got != "42501" {
			t.Errorf("%s: SQLSTATE %q (%s), want 42501", c.name, got, msg)
		}
	}
	if got, msg := appStatementState(ctx, t, conn, tenant, `TRUNCATE crm.lead_notes`); got != "42501" {
		t.Errorf("TRUNCATE as the role: SQLSTATE %q (%s), want 42501", got, msg)
	}
	if got, msg := appStatementState(ctx, t, conn, tenant, `SELECT count(*) FROM crm.lead_notes WHERE tenant_id = $1`, tenant); got != "" {
		t.Errorf("SELECT as the role: SQLSTATE %q (%s)", got, msg)
	}
}

// appInsertErr is insertLeadNote as the application role under the tenant, the error as is.
func appInsertErr(ctx context.Context, t *testing.T, conn *pgx.Conn, tenant string, args []any) error {
	t.Helper()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenant); err != nil {
		t.Fatal(err)
	}
	_, err = tx.Exec(ctx, insertLeadNote, args...)
	return err
}
