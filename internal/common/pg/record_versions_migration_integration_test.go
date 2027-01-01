//go:build integration

package pg_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
)

// A screen keeps a command id until the record it read changes (PBI-97), so every record with a
// row action counts its own writes, whichever statement makes them.
func TestRecordVersions_EveryRowActionRecordCountsItsWrites(t *testing.T) {
	t.Parallel()
	db, err := sql.Open("pgx", emptyDatabase(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, pg.EnsureGooseDialect())
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	require.NoError(t, goose.UpContext(ctx, db, migrationsDir(t)))
	for _, table := range []string{
		"orders.orders", "orders.approval_requests", "dispatch.consignment_notes",
		"inventory.stock_change_requests", "inventory.stock_counts", "platform.lead_purchases",
		"tasks.task_series", "tasks.work_items",
	} {
		var bumps bool
		require.NoError(t, db.QueryRowContext(ctx, `SELECT EXISTS(
			SELECT 1 FROM pg_trigger g JOIN pg_proc p ON p.oid = g.tgfoid
			WHERE g.tgrelid = $1::regclass AND p.proname = 'bump_version')`, table).Scan(&bumps))
		require.True(t, bumps, "%s does not count its writes", table)
	}
}
