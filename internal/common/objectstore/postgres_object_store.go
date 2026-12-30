package objectstore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// Postgres keeps the files in common.stored_files. A key is "t/<tenant id>/...": the tenant it
// names scopes the row, so a share-link visitor's read needs no tenant of its own.
type Postgres struct{ tx *pg.Transactor }

// NewPostgres builds the store.
func NewPostgres(tx *pg.Transactor) Postgres { return Postgres{tx: tx} }

const insertFile = `INSERT INTO common.stored_files (tenant_id, object_key, content_type, body)
VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING`

// Put writes body under a key that holds nothing yet (ErrObjectExists otherwise).
func (s Postgres) Put(ctx context.Context, key string, body []byte, contentType string) error {
	return s.in(ctx, key, func(ctx context.Context, tx pgx.Tx, tenant tenancy.ID) error {
		return insert(ctx, tx, tenant, key, body, contentType)
	})
}

func insert(ctx context.Context, tx pgx.Tx, tenant tenancy.ID, key string, body []byte, contentType string) error {
	tag, err := tx.Exec(ctx, insertFile, tenant.String(), key, contentType, body)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrObjectExists
	}
	return err
}

// PutFile writes the file at path to an export key, replacing what an earlier attempt left there
// (ErrObjectExists if another attempt takes the key meanwhile).
//
// shortcut: PutFile and Get hold the whole file in memory, a download included: stream in chunks if
// exports outgrow the worker or many are downloaded at once.
func (s Postgres) PutFile(ctx context.Context, key, path, contentType string) error {
	body, err := os.ReadFile(path) //nolint:gosec // G304: the caller's own temporary file.
	if err != nil {
		return fmt.Errorf("objectstore: read %s: %w", key, err)
	}
	return s.in(ctx, key, func(ctx context.Context, tx pgx.Tx, tenant tenancy.ID) error {
		if _, err := tx.Exec(ctx, `DELETE FROM common.stored_files WHERE tenant_id = $1 AND object_key = $2`, tenant.String(), key); err != nil {
			return err
		}
		return insert(ctx, tx, tenant, key, body, contentType)
	})
}

// Get opens the object of key and tells its size (ErrObjectNotFound).
func (s Postgres) Get(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	var body []byte
	err := s.in(ctx, key, func(ctx context.Context, tx pgx.Tx, tenant tenancy.ID) error {
		err := tx.QueryRow(ctx, `SELECT body FROM common.stored_files WHERE tenant_id = $1 AND object_key = $2`, tenant.String(), key).Scan(&body)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrObjectNotFound
		}
		return err
	})
	if err != nil {
		return nil, 0, err
	}
	return io.NopCloser(bytes.NewReader(body)), int64(len(body)), nil
}

func (s Postgres) in(ctx context.Context, key string, fn func(context.Context, pgx.Tx, tenancy.ID) error) error {
	rest, ok := strings.CutPrefix(key, "t/")
	id, _, found := strings.Cut(rest, "/")
	if !ok || !found || id == "" {
		return fmt.Errorf("objectstore: key %q names no tenant", key)
	}
	tenant := tenancy.ID(id)
	err := s.tx.JoinTxPgxTenantCustomPlans(ctx, tenant, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, tx, tenant)
	})
	if err != nil {
		return fmt.Errorf("objectstore: %s: %w", key, err)
	}
	return nil
}
