// lazy.go: a pool for unit tests that must build a composition (adapters refuse a nil pool) without
// a database. Unit test files may not import the driver, so the pool is made here.
package pgtest

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// LazyPool is a pool that never connects: no minimum connections (nothing is dialled at start), a
// health check too slow to ever fire, no metrics registered. A query through it fails to connect.
// It is closed when the test ends.
func LazyPool(t testing.TB) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig("postgres://lazy:lazy@127.0.0.1:1/lazy")
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 1
	cfg.MinConns = 0
	cfg.MaxConnLifetime = time.Hour
	cfg.HealthCheckPeriod = 24 * time.Hour
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}
