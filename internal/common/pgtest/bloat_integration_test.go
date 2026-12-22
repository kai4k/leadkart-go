//go:build integration

// arch-test:no-timeout-needed — the package's own container; everything here is a short statement on a throwaway table.
// arch-test:raw-sql-reason — drives VACUUM FULL and TRUNCATE on a throwaway table to show which pages each leaves
//   behind; the statements under test are PostgreSQL's own, not a module's query, so no generated query can express them.

package pgtest_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

// The pages a plan gate is priced on are the pages the table physically holds, and VACUUM FULL can only remove a dead
// tuple no open snapshot can still see. A session that is merely inside a transaction — a connection released
// mid-transaction, a package's second pool, another database of the same server — pins the cluster-wide oldest xmin,
// so a gate's bulk seed that was DELETEd leaves its pages in place and the next plan is priced on a table several
// times its live size: a Seq Scan then beats the index under test and the gate fails for a reason no reader can see.
// TRUNCATE gives the storage back whatever any session holds.
func TestVACUUMFull_KeepsThePagesASnapshotStillSees(t *testing.T) {
	owner := ownerConn(t)
	ctx := t.Context()
	for _, stmt := range []string{
		`DROP SCHEMA IF EXISTS pgtest_bloat CASCADE`,
		`CREATE SCHEMA pgtest_bloat`,
		`CREATE TABLE pgtest_bloat.items (id uuid PRIMARY KEY, tenant_id uuid NOT NULL, payload text NOT NULL)`,
		`CREATE INDEX idx_bloat_tenant_id ON pgtest_bloat.items (tenant_id, id)`,
		`INSERT INTO pgtest_bloat.items
		   SELECT md5('bloat' || g)::uuid, md5('company' || (g % 40))::uuid, md5('payload' || g)
		   FROM generate_series(1, 20000) g`,
		`ANALYZE pgtest_bloat.items`,
	} {
		_, err := owner.Exec(ctx, stmt)
		require.NoError(t, err, stmt)
	}
	t.Cleanup(func() { _, _ = owner.Exec(context.WithoutCancel(ctx), `DROP SCHEMA pgtest_bloat CASCADE`) })

	seeded := tablePages(t, ctx, owner)
	require.Greater(t, seeded, 100, "20000 rows should occupy more than a hundred pages")

	// A transaction that only ever ran `SELECT 1`, so it holds no lock on the table: VACUUM FULL can take its
	// ACCESS EXCLUSIVE lock and still cannot remove what this snapshot can see.
	holder, err := sharedPG.Pool().Begin(ctx)
	require.NoError(t, err)
	var one int
	require.NoError(t, holder.QueryRow(ctx, `SELECT 1`).Scan(&one))
	t.Cleanup(func() { _ = holder.Rollback(context.WithoutCancel(ctx)) })

	_, err = owner.Exec(ctx, `DELETE FROM pgtest_bloat.items`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `VACUUM FULL ANALYZE pgtest_bloat.items`)
	require.NoError(t, err)

	held := tablePages(t, ctx, owner)
	require.Greater(t, held, seeded/2,
		"VACUUM FULL kept the deleted rows' pages while a snapshot could still see them")
	live, dead := tableCounts(t, ctx, owner)
	t.Logf("pages: seeded %d, after the delete and VACUUM FULL under an open snapshot %d; counters: live %d, dead %d",
		seeded, held, live, dead)

	// The counter-half cannot be asserted here: this package's databases share one server with every other package's,
	// and a transaction open in ANY of them pins the same cluster-wide oldest xmin, so the pages may stay whatever
	// this test does. Measured 247 either way (see the log line below) — that is the point of the TRUNCATE half.
	require.NoError(t, holder.Rollback(ctx))
	_, err = owner.Exec(ctx, `VACUUM FULL ANALYZE pgtest_bloat.items`)
	require.NoError(t, err)
	t.Logf("pages after a second VACUUM FULL with this test's own snapshot closed: %d (not asserted: a transaction open "+
		"in any other database of this server pins the same xmin)", tablePages(t, ctx, owner))

	// The gate-side answer: TRUNCATE swaps the storage instead of rewriting it, so a gate that owns its tables'
	// storage is priced on the rows it seeded whatever any other session is doing.
	for _, stmt := range []string{
		`INSERT INTO pgtest_bloat.items
		   SELECT md5('again' || g)::uuid, md5('company' || (g % 40))::uuid, md5('payload' || g)
		   FROM generate_series(1, 20000) g`,
		`ANALYZE pgtest_bloat.items`,
	} {
		_, err := owner.Exec(ctx, stmt)
		require.NoError(t, err, stmt)
	}
	pinned, err := sharedPG.Pool().Begin(ctx)
	require.NoError(t, err)
	require.NoError(t, pinned.QueryRow(ctx, `SELECT 1`).Scan(&one))
	t.Cleanup(func() { _ = pinned.Rollback(context.WithoutCancel(ctx)) })
	_, err = owner.Exec(ctx, `DELETE FROM pgtest_bloat.items`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `TRUNCATE pgtest_bloat.items`)
	require.NoError(t, err)
	require.Less(t, tablePages(t, ctx, owner), 10, "TRUNCATE gave the pages back with the snapshot still open")
}

// tablePages is the pages the table physically holds (its indexes' pages are not counted: the gates price the table
// read, and an index's height shows up in the plan the same way).
func tablePages(t *testing.T, ctx context.Context, owner *pgx.Conn) int {
	t.Helper()
	var pages int
	require.NoError(t, owner.QueryRow(ctx,
		`SELECT relpages FROM pg_class WHERE oid = 'pgtest_bloat.items'::regclass`).Scan(&pages))
	return pages
}

// tableCounts is what the statistics collector reports for the table: the live rows it estimates and the dead tuples it
// counts. The pair is what a detector would have to read to notice a table whose storage is not the seed's.
func tableCounts(t *testing.T, ctx context.Context, owner *pgx.Conn) (live, dead int64) {
	t.Helper()
	require.NoError(t, owner.QueryRow(ctx,
		`SELECT n_live_tup, n_dead_tup FROM pg_stat_all_tables WHERE relid = 'pgtest_bloat.items'::regclass`).
		Scan(&live, &dead))
	return live, dead
}
