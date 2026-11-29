//go:build integration

// TestMain + shared pool for the purchase/adapters integration package. One Postgres testcontainer and
// one shared app-role pool; per-test isolation comes from a fresh tenant id and RLS (every table is
// tenant-scoped). Mirrors the dispatch and orders fixture.

package adapters_test

import (
	"fmt"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"
	"go.uber.org/goleak"

	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// sharedPG is the per-package container and app-role pool, set by TestMain.
//
// nolint:gochecknoglobals // canonical TestMain shared-fixture pattern
var sharedPG *pgtest.Container

// TestMain bootstraps one container, applies every migration, then wraps m.Run() with goleak's leak check.
func TestMain(m *testing.M) {
	code := pgtest.RunMain(m, pgtest.Config{
		TruncateSchemas: []string{"purchase"},
	}, func(c *pgtest.Container) {
		sharedPG = c
	})

	if err := goleak.Find(pgtest.GoleakOptions()...); err != nil {
		fmt.Fprintf(os.Stderr, "goleak: %v\n", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

// purchasePool returns the shared package-scoped pool.
func purchasePool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return sharedPG.Pool()
}
