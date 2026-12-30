//go:build integration

// Runs the goose migrations and probes common.stored_files as the application role.
package pg_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Another company sees no row and deletes none; only an export file is ever deleted; nothing is rewritten.
func TestStoredFilesMigration_OnlyExportsAreDeleted(t *testing.T) {
	t.Parallel()
	_, db, conn := receiptsDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	tenant, other := uuid.NewString(), uuid.NewString()
	upload, export := "t/"+tenant+"/files/logo", "t/"+tenant+"/exports/one"
	for _, key := range []string{upload, export} {
		ownerRow(ctx, t, db, `INSERT INTO common.stored_files (tenant_id, object_key, content_type, body) VALUES ($1, $2, 'text/plain', 'x')`, tenant, key)
	}
	deleted := func(as, key string) int64 {
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err = tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, as); err != nil {
			t.Fatal(err)
		}
		tag, err := tx.Exec(ctx, `DELETE FROM common.stored_files WHERE object_key = $1`, key)
		if err != nil {
			t.Fatal(err)
		}
		return tag.RowsAffected()
	}
	visible := func(as string) (n int) {
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err = tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, as); err != nil {
			t.Fatal(err)
		}
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM common.stored_files WHERE object_key = $1`, upload).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if own, others := visible(tenant), visible(other); own != 1 || others != 0 {
		t.Errorf("reading an upload: its company sees %d, another sees %d, want 1 and 0", own, others)
	}
	for _, c := range []struct {
		name, as, key string
		want          int64
	}{
		{"an upload", tenant, upload, 0},
		{"another company's export", other, export, 0},
		{"its own export", tenant, export, 1},
	} {
		if got := deleted(c.as, c.key); got != c.want {
			t.Errorf("deleting %s: %d rows, want %d", c.name, got, c.want)
		}
	}
	if got, msg := appStatementState(ctx, t, conn, tenant, `UPDATE common.stored_files SET body = 'y'`); got != "42501" {
		t.Errorf("UPDATE as the role: SQLSTATE %q (%s), want 42501", got, msg)
	}
}
