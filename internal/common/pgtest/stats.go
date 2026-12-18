//go:build integration

package pgtest

import (
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

// relationStatsSQL answers, for the tables a plan read (named directly, or as the table of an index it named), what the planner knows of them:
// the tuple count the last ANALYZE or VACUUM recorded (reltuples, -1 when none ever ran), the pages that count was taken over (relpages) and the
// pages the table holds now (the physical size, exact and immediate: no statistics collector, no privilege, no lag).
const relationStatsSQL = `
SELECT c.oid::regclass::text, c.reltuples, c.relpages::bigint, (pg_relation_size(c.oid) / current_setting('block_size')::bigint)::bigint
FROM   pg_class c
WHERE  c.oid IN (
         SELECT t.oid FROM pg_class t JOIN pg_namespace n ON n.oid = t.relnamespace
         WHERE  t.relname = ANY($1) AND t.relkind IN ('r', 'p') AND n.nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast')
         UNION
         SELECT i.indrelid FROM pg_index i JOIN pg_class ic ON ic.oid = i.indexrelid JOIN pg_namespace n ON n.oid = ic.relnamespace
         WHERE  ic.relname = ANY($2) AND n.nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast'))
ORDER  BY 1`

// StaleStatistics answers what is wrong with the statistics under a plan, one finding per table: the planner priced the plan from the statistics
// of the tables it reads, so a gate over a table those statistics do not describe proves nothing about the plan production gets. A table is
// refused when
//   - it was never analysed (reltuples is -1: no ANALYZE or VACUUM ran since it was created, whatever the seed wrote), or
//   - it holds more pages than the last ANALYZE or VACUUM saw (it was extended after: rows were seeded, or written by a test that does not own
//     the table, since).
//
// Both are read from the catalogue and the table's physical size, so they are exact and immediate (the statistics collector lags a flush interval
// behind). The second test cannot see a write that fits in free space, an UPDATE or a DELETE that leaves the size alone; a seed that does those
// (the gates of the walks UPDATE rows on purpose) runs VACUUM (ANALYZE), which also clears the dead index entries the exact read count would see.
func StaleStatistics(t testing.TB, db Beginner, plan string) []string {
	t.Helper()
	var relations, indexes []string
	ParsePlan(t, plan).Walk(func(n PlanNode) {
		if n.Relation != "" {
			relations = append(relations, n.Relation)
		}
		if n.IndexName != "" {
			indexes = append(indexes, n.IndexName)
		}
	})
	if len(relations)+len(indexes) == 0 {
		return nil
	}
	ctx := t.Context()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatalf("pgtest: statistics: begin: %v", err)
		return nil
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, relationStatsSQL, slices.Compact(slices.Sorted(slices.Values(relations))), slices.Compact(slices.Sorted(slices.Values(indexes))))
	if err != nil {
		t.Fatalf("pgtest: statistics: %v", err)
		return nil
	}
	type stat struct {
		table             string
		tuples            float32
		recorded, current int64
	}
	stats, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (stat, error) {
		var s stat
		return s, r.Scan(&s.table, &s.tuples, &s.recorded, &s.current)
	})
	if err != nil {
		t.Fatalf("pgtest: statistics: %v", err)
		return nil
	}
	var out []string
	for _, s := range stats {
		switch {
		case s.tuples < 0:
			out = append(out, fmt.Sprintf("%s was never analysed: its statistics are the planner's defaults, not the seed's (ANALYZE it after seeding)", s.table))
		case s.current > s.recorded:
			out = append(out, fmt.Sprintf("%s holds %d pages, the last ANALYZE saw %d: it was written after its statistics were taken (ANALYZE it after the seed; a row the row's seed does not own is a write from another test)", s.table, s.current, s.recorded))
		}
	}
	return out
}
