//go:build integration

// arch-test:raw-sql-reason — reads pg_statistic, pg_class and pg_stats to build and verify table statistics: catalog
//   introspection is the subject.

package pgtest

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// The planner prices a plan from the statistics of the tables it reads, so a gate over a table those statistics do not describe proves nothing
// about the plan production gets. A gate therefore accepts only tables its own test SEEDED and ANALYSED: [Analyze] (or [Seeded], after a
// seed that ran VACUUM (ANALYZE) or ANALYZE itself, and [SeedTail], which does) records the table's statistics right then, per test; the gate
// refuses a plan that reads a table outside that record, or one whose statistics changed since. Ownership is the point: a table another test
// analysed (or left half-seeded) is not this test's seed, and a plan over it describes that test's data, not this one's.

// OwnerDB is the schema owner's connection (or pool) a seed writes and analyses through.
type OwnerDB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// ownedStat is what the planner knew of a table when its test finished seeding it.
type ownedStat struct {
	pages     int64   // relpages
	tuples    float32 // reltuples
	statsRows int64   // rows of pg_stats: 0 with tuples > 0 is a table vacuumed but never analysed
}

var (
	ownedMu sync.Mutex
	owned   = map[string]map[string]ownedStat{} // test name -> "schema.table" -> statistics
	began   = map[string]int64{}                // test name -> the transaction id the shared database had reached when the test began (see [RecordStart])
)

// RecordStart notes the transaction id the database has reached now, as the start of the test: [Seeded] then accepts only statistics written after it
// (ANALYZE rewrites a table's pg_statistic rows, so their xmin is the analysing transaction), which makes "this test analysed it" something the
// database proves instead of something the caller says. [Container.GiveBack] calls it, as every seeding test does before it seeds.
func RecordStart(t testing.TB, owner OwnerDB) {
	t.Helper()
	rows, err := owner.Query(t.Context(), `SELECT (txid_current() % 4294967296)::bigint`)
	if err != nil {
		t.Fatalf("pgtest.RecordStart: %v", err)
		return
	}
	xid, err := pgx.CollectOneRow(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatalf("pgtest.RecordStart: %v", err)
		return
	}
	ownedMu.Lock()
	began[t.Name()] = xid
	ownedMu.Unlock()
	name := t.Name()
	t.Cleanup(func() {
		ownedMu.Lock()
		delete(began, name)
		ownedMu.Unlock()
	})
}

// startOf is the recorded start of the test named name or of the nearest test above it, and whether there is one.
func startOf(name string) (int64, bool) {
	ownedMu.Lock()
	defer ownedMu.Unlock()
	for {
		if x, ok := began[name]; ok {
			return x, true
		}
		i := strings.LastIndex(name, "/")
		if i < 0 {
			return 0, false
		}
		name = name[:i]
	}
}

// claimFinding says why table's statistics are not this test's own: they were written before the test began. A table with no statistics
// (never analysed, or only vacuumed) is not judged here, the gate that plans over it refuses it by name; a test with no recorded start is
// not judged either.
func claimFinding(ctx context.Context, owner OwnerDB, name string, table string) (string, error) {
	start, ok := startOf(name)
	if !ok {
		return "", nil
	}
	rows, err := owner.Query(ctx, `SELECT COALESCE(max(xmin::text::bigint), 0) FROM pg_statistic WHERE starelid = $1::regclass`, table)
	if err != nil {
		return "", err
	}
	xmin, err := pgx.CollectOneRow(rows, pgx.RowTo[int64])
	if err != nil {
		return "", err
	}
	if xmin != 0 && xmin <= start {
		return fmt.Sprintf("pgtest.Seeded %s: its statistics were written by transaction %d, before this test began (transaction %d): another test analysed it, this one did not", table, xmin, start), nil
	}
	return "", nil
}

// Analyze runs ANALYZE on each table (as the owner) and records it as the test's own seeded table ([Seeded]).
func Analyze(t testing.TB, owner OwnerDB, tables ...string) {
	t.Helper()
	for _, table := range tables {
		if _, err := owner.Exec(t.Context(), "ANALYZE "+table); err != nil {
			t.Fatalf("pgtest.Analyze %s: %v", table, err)
			return
		}
	}
	Seeded(t, owner, tables...)
}

// Seeded records each table's statistics as they are now, as the test's own seeded tables: call it right after the seed's own ANALYZE or
// VACUUM (ANALYZE). It records what it finds, never repairs it: a table never analysed, or vacuumed and never analysed, is refused by the
// gate that plans over it, naming the table. The record lives for the test (and its subtests).
func Seeded(t testing.TB, owner OwnerDB, tables ...string) {
	t.Helper()
	ctx := t.Context()
	for _, table := range tables {
		rows, err := owner.Query(ctx, `
			SELECT format('%I.%I', n.nspname, c.relname), c.relpages::bigint, c.reltuples,
			       (SELECT count(*) FROM pg_stats s WHERE s.schemaname = n.nspname AND s.tablename = c.relname)
			FROM   pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE  c.oid = $1::regclass`, table)
		if err != nil {
			t.Fatalf("pgtest.Seeded %s: %v", table, err)
			return
		}
		type rec struct {
			name string
			ownedStat
		}
		got, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (rec, error) {
			var x rec
			return x, r.Scan(&x.name, &x.pages, &x.tuples, &x.statsRows)
		})
		if err != nil || len(got) != 1 {
			t.Fatalf("pgtest.Seeded %s: not one table (%d rows, %v)", table, len(got), err)
			return
		}
		if why, err := claimFinding(ctx, owner, t.Name(), table); err != nil {
			t.Fatalf("pgtest.Seeded %s: %v", table, err)
			return
		} else if why != "" {
			t.Fatal(why)
			return
		}
		ownedMu.Lock()
		if owned[t.Name()] == nil {
			owned[t.Name()] = map[string]ownedStat{}
			name := t.Name()
			t.Cleanup(func() {
				ownedMu.Lock()
				delete(owned, name)
				ownedMu.Unlock()
			})
		}
		owned[t.Name()][got[0].name] = got[0].ownedStat
		ownedMu.Unlock()
	}
}

// ownedBy is the record of the test named name, or of the nearest test above it (a subtest gates over its parent's seed).
func ownedBy(name string) map[string]ownedStat {
	ownedMu.Lock()
	defer ownedMu.Unlock()
	for {
		if m, ok := owned[name]; ok {
			return m
		}
		i := strings.LastIndex(name, "/")
		if i < 0 {
			return nil
		}
		name = name[:i]
	}
}

// relationNamesSQL resolves what a plan read to "schema.table" names. A node of a verbose plan names its schema; an index with no table node
// of its own (a Bitmap Index Scan) is resolved through the table it indexes, in every schema that holds an index of that name.
const relationNamesSQL = `
SELECT format('%I.%I', n.nspname, t.relname)
FROM   pg_class t JOIN pg_namespace n ON n.oid = t.relnamespace
WHERE  t.relkind IN ('r', 'p') AND n.nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast') AND (
         (n.nspname, t.relname) IN (SELECT * FROM unnest($1::text[], $2::text[]))
      OR t.relname = ANY($3)
      OR t.oid IN (SELECT i.indrelid FROM pg_index i JOIN pg_class ic ON ic.oid = i.indexrelid WHERE ic.relname = ANY($4)))`

// currentStatsSQL is what the planner knows of the tables now: the tuple count the last ANALYZE or VACUUM recorded (reltuples, -1 when none
// ever ran), the pages that count was taken over (relpages) and the pages the table holds (the physical size: exact and immediate, no
// statistics collector, no privilege, no lag).
const currentStatsSQL = `
SELECT format('%I.%I', n.nspname, c.relname), c.reltuples, c.relpages::bigint, (pg_relation_size(c.oid) / current_setting('block_size')::bigint)::bigint
FROM   pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE  format('%I.%I', n.nspname, c.relname) = ANY($1)`

// StaleStatistics answers what is wrong with the statistics under a verbose plan, one finding per table the plan reads. A table is refused when
//   - it is not one the test seeded and analysed ([Analyze], [Seeded]): its statistics describe another test's data, or none;
//   - it was never analysed (reltuples is -1), or vacuumed and never analysed (a count with no column statistics);
//   - its statistics changed since the test recorded them (another ANALYZE or VACUUM, a test that wrote and analysed it), or it holds more
//     pages than they saw (rows were written after: by the seed past its ANALYZE, or by a test that does not own the table).
//
// The plan is EXPLAIN (VERBOSE) text, so each relation is resolved with its schema. The size test cannot see a write that fits in free space,
// an UPDATE or a DELETE that leaves the size alone; a seed that does those (the walk gates UPDATE rows on purpose) runs VACUUM (ANALYZE), which
// also clears the dead index entries the exact read count would see.
func StaleStatistics(t testing.TB, db Beginner, plan string) []string {
	t.Helper()
	var schemas, names, bare, indexes []string
	ParsePlan(t, plan).Walk(func(n PlanNode) {
		switch {
		case n.Relation != "" && n.Schema != "":
			schemas, names = append(schemas, n.Schema), append(names, n.Relation)
		case n.Relation != "":
			bare = append(bare, n.Relation)
		case n.IndexName != "":
			indexes = append(indexes, n.IndexName)
		}
	})
	if len(names)+len(bare)+len(indexes) == 0 {
		return nil
	}
	ctx := t.Context()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatalf("pgtest: statistics: begin: %v", err)
		return nil
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var tables []string
	rows, err := tx.Query(ctx, relationNamesSQL, schemas, names, bare, indexes)
	if err == nil {
		tables, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		t.Fatalf("pgtest: statistics: %v", err)
		return nil
	}
	slices.Sort(tables)
	tables = slices.Compact(tables)
	rows, err = tx.Query(ctx, currentStatsSQL, tables)
	if err != nil {
		t.Fatalf("pgtest: statistics: %v", err)
		return nil
	}
	type stat struct {
		table             string
		tuples            float32
		recorded, current int64
	}
	now, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (stat, error) {
		var s stat
		return s, r.Scan(&s.table, &s.tuples, &s.recorded, &s.current)
	})
	if err != nil {
		t.Fatalf("pgtest: statistics: %v", err)
		return nil
	}
	seeded := ownedBy(t.Name())
	var out []string
	for _, s := range now {
		mine, ok := seeded[s.table]
		switch {
		case !ok:
			out = append(out, fmt.Sprintf("%s is read by the plan but this test never seeded and analysed it (pgtest.Analyze, or pgtest.Seeded after the seed's own ANALYZE): its statistics describe another test's data or none", s.table))
		case mine.tuples < 0:
			out = append(out, fmt.Sprintf("%s was never analysed: its statistics are the planner's defaults, not the seed's (ANALYZE it after seeding)", s.table))
		case mine.tuples > 0 && mine.statsRows == 0:
			out = append(out, fmt.Sprintf("%s was vacuumed but never analysed: it has a tuple count and no column statistics (ANALYZE it after seeding)", s.table))
		case s.tuples != mine.tuples || s.recorded != mine.pages:
			out = append(out, fmt.Sprintf("%s statistics changed since this test recorded them (%v tuples over %d pages, now %v over %d): another ANALYZE or VACUUM ran on it", s.table, mine.tuples, mine.pages, s.tuples, s.recorded))
		case s.current > s.recorded:
			out = append(out, fmt.Sprintf("%s holds %d pages, the last ANALYZE saw %d: it was written after its statistics were taken (ANALYZE it after the seed; a row the row's seed does not own is a write from another test)", s.table, s.current, s.recorded))
		}
	}
	return out
}
