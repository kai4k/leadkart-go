//go:build integration

// arch-test:raw-sql-reason — goose schema-migration test: the constraints, row policies and
// privileges of the documents schema are asserted against the SQL itself.
package pg_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pressly/goose/v3"

	"github.com/leadkart/leadkart-go/internal/common/pg"
)

const documentsInitMigration = 20261230010001

const (
	insertFile = `INSERT INTO documents.files (tenant_id, id, purpose, content_type, size_bytes, width, height, sha256,
		object_key, original_name, created_by_membership_id, created_by_operator_person_id, created_at)
		VALUES ($1, $2, $3, 'image/png', $4, 10, 10, decode(repeat('ab', 32), 'hex'), 'k', 'logo.png', $5, $6, now())`
	insertRendition = `INSERT INTO documents.renditions (tenant_id, id, kind, source_id, source_version, variant, number,
		template_version, object_key, sha256, size_bytes, page_count, trigger, rendered_at)
		VALUES ($1, $2, 'invoice', $3, $4, $5, 'INV-1', 1, 'k', decode(repeat('ab', 32), 'hex'), 10, 1, 'requested', now())`
	insertShareLink = `INSERT INTO documents.share_links (tenant_id, id, rendition_id, variant, kind, source_id, token_sha256,
		expires_at, created_at, created_by_membership_id)
		VALUES ($1, $2, $3, 'print', 'invoice', $4, decode(repeat($5, 32), 'hex'), now() + interval '7 days', now(), $6)`
)

func documentsDB(t *testing.T) (context.Context, *sql.DB) {
	t.Helper()
	dsn := startPostgres(t)
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	createAppRole(t, db)
	applyMigrations(t, dsn)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	t.Cleanup(cancel)
	return ctx, db
}

// appTx runs fn in a transaction as the application role, scoped to the company, and rolls it back
// unless fn's statements succeeded.
func appTx(ctx context.Context, t *testing.T, db *sql.DB, tenantID string, fn func(*sql.Tx) error) error {
	t.Helper()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SET LOCAL ROLE leadkart_app`); err != nil {
		t.Fatalf("set role: %v", err)
	}
	if _, err := tx.ExecContext(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenantID); err != nil {
		t.Fatalf("set tenant: %v", err)
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func sqlState(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return ""
}

type documentRows struct{ tenant, file, rendition, link, source string }

func seedDocuments(ctx context.Context, t *testing.T, db *sql.DB) documentRows {
	t.Helper()
	r := documentRows{uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()}
	err := appTx(ctx, t, db, r.tenant, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, insertFile, r.tenant, r.file, "letterhead_logo", 100, uuid.NewString(), nil); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, insertRendition, r.tenant, r.rendition, r.source, 0, "print"); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, insertShareLink, r.tenant, r.link, r.rendition, r.source, "cd", uuid.NewString())
		return err
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	return r
}

func TestDocumentsMigration_AppendOnly(t *testing.T) {
	t.Parallel()
	ctx, db := documentsDB(t)
	r := seedDocuments(ctx, t, db)
	for _, q := range []string{
		`UPDATE documents.files SET original_name = 'x'`,
		`DELETE FROM documents.files`,
		`UPDATE documents.renditions SET number = 'x'`,
		`DELETE FROM documents.renditions`,
		`DELETE FROM documents.share_links`,
	} {
		err := appTx(ctx, t, db, r.tenant, func(tx *sql.Tx) error { _, err := tx.ExecContext(ctx, q); return err })
		if sqlState(err) != "42501" {
			t.Errorf("%s: err = %v, want permission denied (42501)", q, err)
		}
	}
	err := appTx(ctx, t, db, r.tenant, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE documents.share_links SET revoked_at = now() WHERE id = $1`, r.link)
		return err
	})
	if err != nil {
		t.Errorf("revoking a link: %v", err)
	}
}

func TestDocumentsMigration_Checks(t *testing.T) {
	t.Parallel()
	ctx, db := documentsDB(t)
	r := seedDocuments(ctx, t, db)
	member := uuid.NewString()
	cases := []struct {
		name, code, query string
		args              []any
	}{
		{"unknown purpose", "23514", insertFile, []any{r.tenant, uuid.NewString(), "avatar", 100, member, nil}},
		{"file over 1 MiB", "23514", insertFile, []any{r.tenant, uuid.NewString(), "signature", 1048577, member, nil}},
		{"two uploaders", "23514", insertFile, []any{r.tenant, uuid.NewString(), "signature", 100, member, uuid.NewString()}},
		{"no uploader", "23514", insertFile, []any{r.tenant, uuid.NewString(), "signature", 100, nil, nil}},
		{"unknown variant", "23514", insertRendition, []any{r.tenant, uuid.NewString(), r.source, 0, "draft"}},
		{"negative version", "23514", insertRendition, []any{r.tenant, uuid.NewString(), r.source, -1, "print"}},
		{"second rendition of a key", "23505", insertRendition, []any{r.tenant, uuid.NewString(), r.source, 0, "print"}},
		{"reused token", "23505", insertShareLink, []any{r.tenant, uuid.NewString(), r.rendition, r.source, "cd", member}},
		{"link without a rendition", "23503", insertShareLink, []any{r.tenant, uuid.NewString(), uuid.NewString(), r.source, "ef", member}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { // arch-test:serial — the cases share one seeded database
			err := appTx(ctx, t, db, r.tenant, func(tx *sql.Tx) error { _, err := tx.ExecContext(ctx, c.query, c.args...); return err })
			if sqlState(err) != c.code {
				t.Errorf("err = %v, want SQLSTATE %s", err, c.code)
			}
		})
	}
}

func TestDocumentsMigration_RLS(t *testing.T) {
	t.Parallel()
	ctx, db := documentsDB(t)
	r := seedDocuments(ctx, t, db)
	other := uuid.NewString()
	for _, table := range []string{"documents.files", "documents.renditions", "documents.share_links"} {
		for tenant, want := range map[string]int{r.tenant: 1, other: 0} {
			var n int
			err := appTx(ctx, t, db, tenant, func(tx *sql.Tx) error {
				return tx.QueryRowContext(ctx, `SELECT count(*) FROM `+table).Scan(&n)
			})
			if err != nil || n != want {
				t.Errorf("%s as %s: %d rows (%v), want %d", table, tenant, n, err, want)
			}
		}
	}
	err := appTx(ctx, t, db, other, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, insertFile, r.tenant, uuid.NewString(), "signature", 100, uuid.NewString(), nil)
		return err
	})
	if sqlState(err) != "42501" {
		t.Errorf("writing another company's file: err = %v, want the row policy (42501)", err)
	}
}

// The Down refuses while a row exists (ADR 0071) and is clean once the schema is empty.
func TestDocumentsMigration_DownRefusesWhileRowsExist(t *testing.T) {
	t.Parallel()
	ctx, db := documentsDB(t)
	seedDocuments(ctx, t, db)
	if err := pg.EnsureGooseDialect(); err != nil {
		t.Fatalf("dialect: %v", err)
	}
	dir := migrationsDir(t)
	if err := goose.DownToContext(ctx, db, dir, documentsInitMigration-1); err == nil {
		t.Fatal("the Down ran while documents rows exist")
	}
	for _, table := range []string{"documents.share_links", "documents.renditions", "documents.files"} {
		exec(ctx, t, db, `DELETE FROM `+table)
	}
	if err := goose.DownToContext(ctx, db, dir, documentsInitMigration-1); err != nil {
		t.Fatalf("down: %v", err)
	}
	if err := goose.UpContext(ctx, db, dir); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
