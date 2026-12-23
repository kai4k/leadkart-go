//go:build integration

package hosttest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	stddb "github.com/leadkart/leadkart-go/internal/common/testsupport/stddb"
)

// OwnerRead runs one typed test-support query (internal/common/testsupport/stdsql) as the database owner, so no
// row-level security is in the way, and answers its result. Tests read and seed through sqlc, never raw SQL (ADR 0004).
func OwnerRead[T any](t *testing.T, pool *pgxpool.Pool, fn func(ctx context.Context, q *stddb.Queries) (T, error)) (out T) {
	t.Helper()
	OwnerDo(t, pool, func(conn *pgx.Conn) (err error) {
		out, err = fn(t.Context(), stddb.New(conn))
		return err
	})
	return out
}

// OwnerExec is [OwnerRead] for a query with no result (a seed, a fault to install).
func OwnerExec(t *testing.T, pool *pgxpool.Pool, fn func(ctx context.Context, q *stddb.Queries) error) {
	t.Helper()
	OwnerRead(t, pool, func(ctx context.Context, q *stddb.Queries) (struct{}, error) { return struct{}{}, fn(ctx, q) })
}

// TenantRead runs one typed test-support query inside the company's own transaction (row-level security applies).
func TenantRead[T any](t *testing.T, pool *pgxpool.Pool, tenantID string, fn func(ctx context.Context, q *stddb.Queries) (T, error)) (out T) {
	t.Helper()
	if err := pg.NewTransactor(pool).WithinTxPgxTenant(t.Context(), tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) (err error) {
		out, err = fn(ctx, stddb.New(tx))
		return err
	}); err != nil {
		t.Fatalf("read in the company's transaction: %v", err)
	}
	return out
}

// TenantDo is [TenantRead] for a unit of work with no result: one transaction, several typed statements.
func TenantDo(t *testing.T, pool *pgxpool.Pool, tenantID string, fn func(ctx context.Context, q *stddb.Queries) error) error {
	t.Helper()
	return pg.NewTransactor(pool).WithinTxPgxTenant(t.Context(), tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, stddb.New(tx))
	})
}
