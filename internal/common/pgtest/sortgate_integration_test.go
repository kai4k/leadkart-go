//go:build integration

// arch-test:no-timeout-needed — t.Context() against the package's own container, whose startup is bounded in RunMain.
// arch-test:raw-sql-reason — builds the throwaway table and indexes the gate plans against; the gate is under test.

package pgtest_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// gateRecorder is a testing.TB that records the findings a gate reports instead of failing the
// test, so a test can prove the gate refuses what it must. Setup failures (Fatalf) stay the real test's.
type gateRecorder struct {
	testing.TB
	findings []string
}

func (r *gateRecorder) Helper() {}

func (r *gateRecorder) Errorf(format string, args ...any) {
	r.findings = append(r.findings, fmt.Sprintf(format, args...))
}

const sortgateCompanies, sortgateRowsEach = 40, 500

// sortgateTable builds pgtest_sortgate.items (40 companies of 500 rows) with two indexes, analysed,
// and answers one company's id.
func sortgateTable(t *testing.T) string {
	t.Helper()
	owner := ownerConn(t)
	ctx := t.Context()
	for _, stmt := range []string{
		`CREATE SCHEMA IF NOT EXISTS pgtest_sortgate`,
		`CREATE TABLE pgtest_sortgate.items (
			id        uuid PRIMARY KEY,
			tenant_id uuid NOT NULL,
			name      text NOT NULL,
			note      text NOT NULL,
			label     text NOT NULL)`,
		`CREATE INDEX idx_sortgate_tenant_name ON pgtest_sortgate.items (tenant_id, name, id)`,
		`CREATE INDEX idx_sortgate_note ON pgtest_sortgate.items (note)`,
		fmt.Sprintf(`INSERT INTO pgtest_sortgate.items (id, tenant_id, name, note, label)
			SELECT md5('item-' || g)::uuid, md5('company-' || (g %% %d))::uuid, md5('name-' || g), md5('note-' || g), md5('label-' || g)
			FROM generate_series(1, %d) g`, sortgateCompanies, sortgateCompanies*sortgateRowsEach),
	} {
		if _, err := owner.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	pgtest.Analyze(t, owner, "pgtest_sortgate.items")
	t.Cleanup(func() { _, _ = owner.Exec(context.WithoutCancel(ctx), `DROP SCHEMA pgtest_sortgate CASCADE`) })
	var company string
	if err := owner.QueryRow(ctx, `SELECT md5('company-1')::uuid::text`).Scan(&company); err != nil {
		t.Fatalf("company: %v", err)
	}
	return company
}

// The gate refuses a plan that reads through another index than the row names, a sequential scan, a
// Sort the row did not count, a counted Sort with no stated bound or whose input no LIMIT bounds (a label is not a bound) and a row with no plan mode; the
// row that states its plan exactly passes, in both modes.
func TestSortGate_FailsOnASeqScanAndOnAnotherIndex(t *testing.T) {
	t.Parallel()
	company := sortgateTable(t)
	db := ownerConn(t)
	byName := pgtest.ShippedStatement(t, "testdata/sortgate.sql", "ListItemsByName")
	byLabel := pgtest.ShippedStatement(t, "testdata/sortgate.sql", "ListItemsByLabel")
	byLower := pgtest.ShippedStatement(t, "testdata/sortgate.sql", "ListItemsByLowerName")
	byLowerPage := pgtest.ShippedStatement(t, "testdata/sortgate.sql", "ListItemsByLowerNameOfAPage")
	byPrefix := pgtest.ShippedStatement(t, "testdata/sortgate.sql", "ListItemsByLowerNamePrefix")
	byNameAsFilter := pgtest.ShippedStatement(t, "testdata/sortgate.sql", "ListItemsByNameKeysetAsFilter")
	byPrefixCte := pgtest.ShippedStatement(t, "testdata/sortgate.sql", "ListItemsByLowerNamePrefixOfACte")
	nameArgs := map[string]any{"tenant_id": company, "after_name": "", "after_id": "00000000-0000-0000-0000-000000000000", "page_limit": 51}
	both := []pgtest.PlanMode{pgtest.Custom, pgtest.Generic}
	right := pgtest.SortGateRow{
		Name: "name:asc", Statement: byName, Named: nameArgs, Tenant: company,
		Modes: both, WantIndexes: []string{"idx_sortgate_tenant_name"},
	}

	for _, tc := range []struct {
		name string
		row  pgtest.SortGateRow
		want []string // a substring of each finding, in order
	}{
		{"the right index", right, nil},
		{"another index", func() pgtest.SortGateRow {
			r := right
			r.WantIndexes = []string{"idx_sortgate_note"}
			return r
		}(), []string{"custom plan reads idx_sortgate_tenant_name, which no want names; reads none of [idx_sortgate_note]", "generic plan reads idx_sortgate_tenant_name, which no want names; reads none of [idx_sortgate_note]"}},
		{"a sequential scan", pgtest.SortGateRow{
			Name: "by label", Statement: byLabel, Named: map[string]any{"label": "x"}, Tenant: company,
			Modes: []pgtest.PlanMode{pgtest.Custom}, WantIndexes: []string{},
		}, []string{"custom plan has a Seq Scan"}},
		{"an uncounted sort", pgtest.SortGateRow{
			Name: "lower(name)", Statement: byLower, Named: map[string]any{"tenant_id": company}, Tenant: company,
			Modes: []pgtest.PlanMode{pgtest.Custom}, WantIndexes: []string{"idx_sortgate_tenant_name"},
		}, []string{"custom plan has 1 Sort node(s), want 0"}},
		{"a counted sort over more rows than its bound", pgtest.SortGateRow{
			Name: "lower(name)", Statement: byLower, Named: map[string]any{"tenant_id": company}, Tenant: company,
			Modes: []pgtest.PlanMode{pgtest.Custom}, WantIndexes: []string{"idx_sortgate_tenant_name"}, WantSorts: 1,
			SortBound: "a page", SortRows: pgtest.SortRowsCeiling,
		}, []string{"sorts rows no LIMIT bounds", "the scans under a Sort read 500 rows, over its bound of 51"}},
		{"a bound set too low", pgtest.SortGateRow{
			Name: "page", Statement: byLowerPage, Named: map[string]any{"tenant_id": company}, Tenant: company,
			Modes: []pgtest.PlanMode{pgtest.Custom}, WantIndexes: []string{"idx_sortgate_tenant_name"}, WantSorts: 1,
			SortBound: "one page (20 rows) of the index walk", SortRows: 1,
		}, []string{"over its bound of 1 ("}},
		{"a bound set too low in the generic plan", pgtest.SortGateRow{
			Name: "page", Statement: byLowerPage, Named: map[string]any{"tenant_id": company}, Tenant: company,
			Modes: []pgtest.PlanMode{pgtest.Generic}, WantIndexes: []string{"idx_sortgate_tenant_name"}, WantSorts: 1,
			SortBound: "one page (20 rows) of the index walk", SortRows: 1,
		}, []string{"over its bound of 1 ("}},
		{"a bound past a page", pgtest.SortGateRow{
			Name: "lower(name)", Statement: byLower, Named: map[string]any{"tenant_id": company}, Tenant: company,
			Modes: []pgtest.PlanMode{pgtest.Custom}, WantIndexes: []string{"idx_sortgate_tenant_name"}, WantSorts: 1,
			SortBound: "the company", SortRows: 500,
		}, []string{"SortRows 500 must be between 1 and 51"}},
		{"a small range no LIMIT bounds", pgtest.SortGateRow{
			Name: "prefix", Statement: byPrefix, Named: map[string]any{"tenant_id": company, "from_name": "a", "to_name": "b"}, Tenant: company,
			Modes: both, WantIndexes: []string{"idx_sortgate_tenant_name"}, WantSorts: 1,
			SortBound: "the rows of one name prefix of one company", SortRows: 51,
		}, []string{"sorts rows no LIMIT bounds", "sorts rows no LIMIT bounds"}},
		{"a small range no LIMIT bounds, read through a CTE", pgtest.SortGateRow{
			Name: "prefix cte", Statement: byPrefixCte, Named: map[string]any{"tenant_id": company, "from_name": "a", "to_name": "b"}, Tenant: company,
			Modes: []pgtest.PlanMode{pgtest.Custom}, WantIndexes: []string{"idx_sortgate_tenant_name"}, WantSorts: 1,
			SortBound: "the rows of one name prefix of one company", SortRows: 51,
		}, []string{"sorts rows no LIMIT bounds"}},
		{"an index the plan reads in another's place", func() pgtest.SortGateRow {
			r := right
			r.WantIndexes = []string{"idx_sortgate_note"}
			r.AltIndexes = map[string][]string{"idx_sortgate_note": {"idx_sortgate_tenant_name"}}
			return r
		}(), nil},
		{"an index outside every group", func() pgtest.SortGateRow {
			r := right
			r.WantIndexes = []string{"idx_sortgate_note"}
			r.AltIndexes = map[string][]string{"idx_sortgate_note": {"idx_sortgate_tenant_other"}}
			return r
		}(), []string{"custom plan reads idx_sortgate_tenant_name, which no want names; reads none of [idx_sortgate_note, idx_sortgate_tenant_other]",
			"generic plan reads idx_sortgate_tenant_name, which no want names; reads none of [idx_sortgate_note, idx_sortgate_tenant_other]"}},
		{"an alternative for no want", func() pgtest.SortGateRow {
			r := right
			r.AltIndexes = map[string][]string{"idx_sortgate_note": {"idx_sortgate_tenant_name"}}
			return r
		}(), []string{"AltIndexes names idx_sortgate_note, which WantIndexes does not"}},
		{"the keyset in the Index Cond", func() pgtest.SortGateRow {
			r := right
			r.WantIndexCond = map[string]string{"idx_sortgate_tenant_name": "ROW(name, id) >"}
			return r
		}(), nil},
		{"a keyset read as a Filter, not an Index Cond", pgtest.SortGateRow{
			Name: "name:asc as filter", Statement: byNameAsFilter, Named: nameArgs, Tenant: company,
			Modes: both, WantIndexes: []string{"idx_sortgate_tenant_name"}, WantIndexCond: map[string]string{"idx_sortgate_tenant_name": "ROW(name, id) >"},
		}, []string{"Index Cond", "Index Cond"}},
		{"an index cond asked of an index the plan does not read", func() pgtest.SortGateRow {
			r := right
			r.WantIndexCond = map[string]string{"idx_sortgate_note": "x"}
			return r
		}(), []string{"idx_sortgate_note", "idx_sortgate_note"}},
		{"a plan check that finds fault", func() pgtest.SortGateRow {
			r := right
			r.PlanChecks = []func(testing.TB, pgtest.PlanMode, string){func(t testing.TB, mode pgtest.PlanMode, _ string) { t.Errorf("name:asc: a fault in the %s plan", mode) }}
			return r
		}(), []string{"a fault in the custom plan", "a fault in the generic plan"}},
		{"two bounds", pgtest.SortGateRow{
			Name: "page", Statement: byLowerPage, Named: map[string]any{"tenant_id": company}, Tenant: company,
			Modes: []pgtest.PlanMode{pgtest.Custom}, WantIndexes: []string{"idx_sortgate_tenant_name"}, WantSorts: 1,
			SortBound: "a page", SortRows: 20, Merged: &pgtest.MergedWalks{Parties: 1, MaxParties: 1},
		}, []string{"states 2 bounds"}},
		{"merged walks of more parties than the code caps", pgtest.SortGateRow{
			Name: "page", Statement: byLowerPage, Named: map[string]any{"tenant_id": company}, Tenant: company,
			Modes: []pgtest.PlanMode{pgtest.Custom}, WantIndexes: []string{"idx_sortgate_tenant_name"}, WantSorts: 1,
			SortBound: "merged walks", Merged: &pgtest.MergedWalks{Parties: 201, MaxParties: 200},
		}, []string{"Merged.Parties 201 must be between 1 and its code cap 200"}},
		{"merged walks within their parties", pgtest.SortGateRow{
			Name: "page", Statement: byLowerPage, Named: map[string]any{"tenant_id": company}, Tenant: company,
			Modes: []pgtest.PlanMode{pgtest.Custom}, WantIndexes: []string{"idx_sortgate_tenant_name"}, WantSorts: 1,
			SortBound: "merged walks", Merged: &pgtest.MergedWalks{Parties: 1, MaxParties: 200},
		}, nil},
		{"merged walks over what their parties allow", pgtest.SortGateRow{
			Name: "lower(name)", Statement: byLower, Named: map[string]any{"tenant_id": company}, Tenant: company,
			Modes: []pgtest.PlanMode{pgtest.Custom}, WantIndexes: []string{"idx_sortgate_tenant_name"}, WantSorts: 1,
			SortBound: "merged walks", Merged: &pgtest.MergedWalks{Parties: 2, MaxParties: 200},
		}, []string{"sorts rows no LIMIT bounds", "read 500 rows, over its bound of 102"}},
		{"a bound on a row that counts no Sort", pgtest.SortGateRow{
			Name: "name:asc", Statement: byName, Named: nameArgs, Tenant: company, Modes: both,
			WantIndexes: []string{"idx_sortgate_tenant_name"}, Merged: &pgtest.MergedWalks{Parties: 1, MaxParties: 1},
		}, []string{"WantSorts 0"}},
		{"a counted sort with no bound", pgtest.SortGateRow{
			Name: "lower(name)", Statement: byLower, Named: map[string]any{"tenant_id": company}, Tenant: company,
			Modes: []pgtest.PlanMode{pgtest.Custom}, WantIndexes: []string{"idx_sortgate_tenant_name"}, WantSorts: 1,
		}, []string{"WantSorts 1 names no SortBound"}},
		{"a counted sort whose bound is only a label", pgtest.SortGateRow{
			Name: "lower(name)", Statement: byLower, Named: map[string]any{"tenant_id": company}, Tenant: company,
			Modes: []pgtest.PlanMode{pgtest.Custom}, WantIndexes: []string{"idx_sortgate_tenant_name"}, WantSorts: 1,
			SortBound: "one company's rows (500): a label the plan does not prove", SortRows: 51,
		}, []string{"sorts rows no LIMIT bounds", "the scans under a Sort read 500 rows, over its bound of 51"}},
		{"a shape that returns rows, asked for one", func() pgtest.SortGateRow {
			r := right
			r.MinRows = 1
			return r
		}(), nil},
		{"a shape that returns no row, asked for one", func() pgtest.SortGateRow {
			r := right
			r.MinRows = 1
			r.Named = map[string]any{"tenant_id": company, "after_name": "~", "after_id": "00000000-0000-0000-0000-000000000000", "page_limit": 51}
			return r
		}(), []string{"returns 0 row(s) under the seed, want at least 1"}},
		{"a statement that fails when run, asked for a row count", pgtest.SortGateRow{
			Name: "fails when run", Statement: pgtest.ShippedStatement(t, "testdata/sortgate.sql", "ListItemsThatFailWhenRun"), Named: map[string]any{"tenant_id": company}, Tenant: company,
			Modes: both, WantIndexes: []string{"idx_sortgate_tenant_name"}, MinRows: 1,
		}, []string{"the statement fails when run: ERROR: division by zero"}},
		{"no plan mode", pgtest.SortGateRow{
			Name: "name:asc", Statement: byName, Named: nameArgs, Tenant: company, WantIndexes: []string{"idx_sortgate_tenant_name"},
		}, []string{"states no plan mode"}},
		{"an index named twice", func() pgtest.SortGateRow {
			r := right
			r.WantIndexes = []string{"idx_sortgate_tenant_name", "idx_sortgate_tenant_name"}
			return r
		}(), []string{"WantIndexes names idx_sortgate_tenant_name twice"}},
		{"an unknown plan mode", pgtest.SortGateRow{
			Name: "name:asc", Statement: byName, Named: nameArgs, Tenant: company, Modes: []pgtest.PlanMode{"auto"},
			WantIndexes: []string{"idx_sortgate_tenant_name"},
		}, []string{`unknown plan mode "auto"`}},
	} {
		// arch-test:serial — every case plans on the one owner connection, which serves one query at a time.
		t.Run(tc.name, func(t *testing.T) {
			rec := &gateRecorder{TB: t}
			pgtest.CheckSortGateRow(rec, db, tc.row)
			if len(rec.findings) != len(tc.want) {
				t.Fatalf("findings %q, want %d matching %q", rec.findings, len(tc.want), tc.want)
			}
			for i, w := range tc.want {
				if !strings.Contains(rec.findings[i], w) || !strings.Contains(rec.findings[i], tc.row.Name) {
					t.Errorf("finding %d = %q, want it to name the row %q and say %q", i, rec.findings[i], tc.row.Name, w)
				}
			}
		})
	}

	// A counted sort over what a LIMIT bounded passes, and so does the whole table through the public gate.
	bounded := pgtest.SortGateRow{
		Name: "lower(name)", Statement: byLowerPage, Named: map[string]any{"tenant_id": company}, Tenant: company,
		Modes: both, WantIndexes: []string{"idx_sortgate_tenant_name"}, WantSorts: 1,
		SortBound: "one page (20 rows) of the index walk", SortRows: 20,
	}
	pgtest.SortGate(t, db, []pgtest.SortGateRow{right, bounded})
}

// The judgement of an analysed plan, handed plans no database makes: a scan that read rows and dropped them counts
// them, a Seq Scan is refused, and a scan that stays within the bound passes.
func TestSortFindings_CountsRowsReadAndRefusesASeqScan(t *testing.T) {
	t.Parallel()
	scan := func(kind string, rows, removed int) string {
		return fmt.Sprintf(`{"Node Type": %q, "Relation Name": "items", "Actual Rows": %d, "Rows Removed by Filter": %d, "Actual Loops": 1}`, kind, rows, removed)
	}
	scanLooped := func(kind string, rows, removed, loops int) string {
		return fmt.Sprintf(`{"Node Type": %q, "Relation Name": "items", "Actual Rows": %d, "Rows Removed by Filter": %d, "Actual Loops": %d}`, kind, rows, removed, loops)
	}
	// a Bitmap Heap Scan over its Bitmap Index Scan: the index scan reports the entries the heap scan then reads
	bitmap := func(rows, recheck int) string {
		return fmt.Sprintf(`{"Node Type": "Bitmap Heap Scan", "Relation Name": "items", "Actual Rows": %d, "Rows Removed by Index Recheck": %d, "Actual Loops": 1, "Plans": [{"Node Type": "Bitmap Index Scan", "Index Name": "i", "Actual Rows": %d, "Actual Loops": 1}]}`, rows, recheck, rows+recheck)
	}
	plan := func(child string) string {
		return `[{"Plan": {"Node Type": "Limit", "Actual Rows": 10, "Actual Loops": 1, "Plans": [{"Node Type": "Sort", "Actual Rows": 10, "Actual Loops": 1, "Plans": [` + child + `]}]}}]`
	}
	subquery := func(child string) string {
		return `{"Node Type": "Subquery Scan", "Actual Rows": 20, "Actual Loops": 1, "Plans": [{"Node Type": "Limit", "Actual Rows": 20, "Actual Loops": 1, "Plans": [` + child + `]}]}`
	}
	row := pgtest.SortGateRow{Name: "r", SortBound: "b", SortRows: 51}
	for _, c := range []struct {
		name  string
		plan  string
		wants string
	}{
		{"a scan within the bound", plan(scan("Index Scan", 20, 5)), ""},
		{"rows removed by the filter count", plan(scan("Index Scan", 20, 40)), "the scans under a Sort read 60 rows, over its bound of 51"},
		{"a Seq Scan", plan(scan("Seq Scan", 20, 0)), "the plan has a Seq Scan (of items)"},
		{"two Seq Scans are one finding", plan(scan("Seq Scan", 20, 0) + "," + scan("Seq Scan", 20, 0)), "the plan has a Seq Scan (of items, items)"},
		{"loops round up: ten rows over five loops", plan(scanLooped("Index Scan", 10, 0, 5)), "read 58 rows"},
		{"a bitmap heap scan counts its recheck once, not its index scan", plan(bitmap(30, 15)), ""},
		{"a bitmap heap scan counts rows removed by recheck", plan(bitmap(30, 30)), "read 60 rows"},
		{"a Subquery Scan is not read twice", plan(subquery(scan("Index Scan", 20, 0))), ""},
		{"a CTE Scan counts the rows it answers", plan(`{"Node Type": "CTE Scan", "CTE Name": "walk", "Actual Rows": 500, "Actual Loops": 1}`), "read 500 rows"},
		{"a Function Scan counts the rows it answers", plan(`{"Node Type": "Function Scan", "Actual Rows": 500, "Actual Loops": 1}`), "read 500 rows"},
		{"a nested loop counts its inner scan over its loops", plan(`{"Node Type": "Nested Loop", "Actual Rows": 100, "Actual Loops": 1, "Plans": [` + scan("Index Scan", 1, 0) + `,` + scanLooped("Index Scan", 10, 0, 10) + `]}`), "read "},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got := pgtest.SortFindings(t, c.plan, row)
			if c.wants == "" {
				if len(got) != 0 {
					t.Fatalf("findings %q, want none", got)
				}
				return
			}
			if len(got) != 1 || !strings.Contains(got[0], c.wants) {
				t.Fatalf("findings %q, want one containing %q", got, c.wants)
			}
		})
	}
}

// ReadsUnder counts what the server says the execution read: a walk of n recursive LIMIT 1 seeks reads exactly n index entries (the
// index-only scan, whatever the rounding of EXPLAIN's per-loop averages), a whole-table count reads every tuple, and the row's budget is
// judged on that number.
func TestReadsUnder_CountsTheIndexEntriesAWalkRead(t *testing.T) {
	t.Parallel()
	company := sortgateTable(t)
	db := ownerConn(t)
	walk := pgtest.ShippedStatement(t, "testdata/sortgate.sql", "WalkItemsByNote")
	for _, steps := range []int32{1, 10, 333, 1001} {
		plan, reads := readsUnder(t, db, company, pgtest.Custom, walk, walk.Args(t, nil, map[string]any{"steps": steps}))
		if reads != int64(steps) {
			t.Errorf("a walk of %d steps read %d, want %d:\n%s", steps, reads, steps, plan)
		}
	}
	count := pgtest.ShippedStatement(t, "testdata/sortgate.sql", "CountItems")
	if _, reads := readsUnder(t, db, company, pgtest.Custom, count, nil); reads < sortgateCompanies*sortgateRowsEach {
		t.Errorf("a count of the table read %d, want at least its %d rows", reads, sortgateCompanies*sortgateRowsEach)
	}
	row := pgtest.SortGateRow{Name: "r", Named: map[string]any{"scan_budget": int32(100)}, ScanBudget: 100, ScanAtLeast: 100}
	for reads, wantFindings := range map[int64]int{99: 1, 100: 0, 101: 0, 102: 1} {
		if got := pgtest.ScanReadFindings(pgtest.Reading{Reads: reads}, row); len(got) != wantFindings {
			t.Errorf("%d reads under a budget of 100 (at least 100): findings %q, want %d", reads, got, wantFindings)
		}
	}
	dead := row
	dead.DeadEntries = 7
	for reads, wantFindings := range map[int64]int{108: 0, 109: 1} {
		if got := pgtest.ScanReadFindings(pgtest.Reading{Reads: reads}, dead); len(got) != wantFindings {
			t.Errorf("%d reads under a budget of 100 with 7 dead entries: findings %q, want %d", reads, got, wantFindings)
		}
	}
}

// A parallel plan's workers count their reads in their own backends, which the transaction's counters never see: ReadsUnder refuses a plan
// with a Gather or Gather Merge (a list read is never parallel) instead of reporting the leader's share as the statement's reads.
func TestReadsUnder_RefusesAParallelPlan(t *testing.T) {
	t.Parallel()
	company := sortgateTable(t)
	db := ownerConn(t)
	ctx := t.Context()
	if _, err := db.Exec(ctx, `SET parallel_setup_cost = 0; SET parallel_tuple_cost = 0; SET min_parallel_table_scan_size = 0; SET min_parallel_index_scan_size = 0`); err != nil {
		t.Fatalf("force parallel plans: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec(context.WithoutCancel(ctx), `RESET parallel_setup_cost; RESET parallel_tuple_cost; RESET min_parallel_table_scan_size; RESET min_parallel_index_scan_size`)
	})
	count := pgtest.ShippedStatement(t, "testdata/sortgate.sql", "CountItems")
	rec := &gateRecorder{TB: t}
	plan, _ := readsUnder(rec, db, company, pgtest.Custom, count, nil)
	if !strings.Contains(plan, `"Gather"`) {
		t.Fatalf("the setup did not force a parallel plan:\n%s", plan)
	}
	if len(rec.findings) != 1 || !strings.Contains(rec.findings[0], "parallel") {
		t.Errorf("findings %q, want one that refuses the parallel plan", rec.findings)
	}
}

// The measurement is calibrated against shapes whose reads are known: a filter inside the seek reads more than its steps (what the gate
// exists to catch), a constant the planner probes the index for costs the execution only its own reads, and a bitmap scan counts the entries
// it collected, not the heap tuples it then fetched.
func TestReadsUnder_CountsFilteredSeeksProbedConstantsAndBitmapScans(t *testing.T) {
	t.Parallel()
	company := sortgateTable(t)
	db := ownerConn(t)
	ctx := t.Context()

	filtered := pgtest.ShippedStatement(t, "testdata/sortgate.sql", "WalkItemsByNoteWithAFilterInTheSeek")
	_, reads := readsUnder(t, db, company, pgtest.Custom, filtered, filtered.Args(t, nil, map[string]any{"steps": int32(100), "label": "8"}))
	if reads <= 100 {
		t.Errorf("100 steps with a filter in the seek read %d, want more than 100", reads)
	}

	probed := pgtest.ShippedStatement(t, "testdata/sortgate.sql", "FirstItemsAfter")
	probedReading := pgtest.ReadsUnder(t, db, company, pgtest.Custom, probed, probed.Args(t, nil, map[string]any{"after": ""}), "")
	if probedReading.Reads != 5 || probedReading.PlanReads == 0 {
		t.Errorf("a LIMIT 5 index read after a probed constant read %d (want exactly 5) with %d planning reads (want some: the probe the subtraction takes off)", probedReading.Reads, probedReading.PlanReads)
	}

	count := pgtest.ShippedStatement(t, "testdata/sortgate.sql", "CountItems")
	if _, reads := readsUnder(t, db, company, pgtest.Custom, count, nil); reads != sortgateCompanies*sortgateRowsEach {
		t.Errorf("a count of the table read %d, want exactly %d", reads, sortgateCompanies*sortgateRowsEach)
	}

	if _, err := db.Exec(ctx, `SET enable_indexscan = off; SET enable_seqscan = off; SET enable_indexonlyscan = off`); err != nil {
		t.Fatalf("force a bitmap scan: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec(context.WithoutCancel(ctx), `RESET enable_indexscan; RESET enable_seqscan; RESET enable_indexonlyscan`)
	})
	bitmap := pgtest.ShippedStatement(t, "testdata/sortgate.sql", "ItemsOfACompany")
	plan, reads := readsUnder(t, db, company, pgtest.Custom, bitmap, bitmap.Args(t, nil, map[string]any{"tenant_id": company}))
	if !strings.Contains(plan, "Bitmap Heap Scan") || reads != sortgateRowsEach {
		t.Errorf("a bitmap scan of one company read %d, want its %d index entries (plan has a Bitmap Heap Scan: %v)", reads, sortgateRowsEach, strings.Contains(plan, "Bitmap Heap Scan"))
	}
}

// readsUnder is [pgtest.ReadsUnder] for a statement that carries no step count: the plan and the reads.
func readsUnder(t testing.TB, db pgtest.Beginner, tenantID string, mode pgtest.PlanMode, s pgtest.Statement, args []any) (string, int64) {
	t.Helper()
	r := pgtest.ReadsUnder(t, db, tenantID, mode, s, args, "")
	return r.Plan, r.Reads
}

// A row that names its step column is held to steps <= reads <= steps + dead entries, from the one transaction's measurement: a walk that
// read fewer entries than it says it stepped over (a missed count) or more (a filter inside the seek) is refused, and so is one that read
// exactly its steps when the seed left dead ones only if the row says none.
func TestReadsUnder_HoldsAWalkToItsOwnStepCount(t *testing.T) {
	t.Parallel()
	company := sortgateTable(t)
	db := ownerConn(t)
	walk := pgtest.ShippedStatement(t, "testdata/sortgate.sql", "WalkItemsByNote")
	m := pgtest.ReadsUnder(t, db, company, pgtest.Custom, walk, walk.Args(t, nil, map[string]any{"steps": int32(50)}), "n")
	if m.Reads != 50 || m.Steps != 50 {
		t.Fatalf("a walk of 50 steps measured reads %d, steps %d, want 50 and 50", m.Reads, m.Steps)
	}
	row := pgtest.SortGateRow{Name: "r", StepsColumn: "n"}
	for name, c := range map[string]struct {
		r    pgtest.Reading
		dead int
		want int
	}{
		"exactly its steps":                {pgtest.Reading{Reads: 50, Steps: 50}, 0, 0},
		"its steps and its dead entries":   {pgtest.Reading{Reads: 57, Steps: 50}, 7, 0},
		"fewer dead entries than the seed": {pgtest.Reading{Reads: 53, Steps: 50}, 7, 0},
		"a step that read two entries":     {pgtest.Reading{Reads: 100, Steps: 50}, 0, 1},
		"more than the dead entries allow": {pgtest.Reading{Reads: 58, Steps: 50}, 7, 1},
		"fewer reads than steps":           {pgtest.Reading{Reads: 49, Steps: 50}, 0, 1},
	} {
		r := row
		r.DeadEntries = c.dead
		if got := pgtest.ScanReadFindings(c.r, r); len(got) != c.want {
			t.Errorf("%s: findings %q, want %d", name, got, c.want)
		}
	}
}

// A row that states the dead entries its seed left holds the server's count to steps + D exactly when it says so (a pin that silently failed
// would let the dead entries be killed, and the count fall under steps + D), and the live steps stay within the budget and its look-ahead row
// whatever D is. A row with a step column and no budget to judge it against is refused, not passed over.
func TestScanReadFindings_DeadEntriesAreExactAndLiveStepsStayInTheBudget(t *testing.T) {
	t.Parallel()
	row := pgtest.SortGateRow{Name: "r", Named: map[string]any{"scan_budget": int32(100)}, ScanBudget: 100, StepsColumn: "n", DeadEntries: 7}
	exact := row
	exact.DeadEntriesExact = true
	for name, c := range map[string]struct {
		r    pgtest.Reading
		row  pgtest.SortGateRow
		want int
	}{
		"fewer dead entries read than the seed left, not asked to be exact": {pgtest.Reading{Reads: 53, Steps: 50}, row, 0},
		"fewer dead entries read than the seed left, asked to be exact":     {pgtest.Reading{Reads: 53, Steps: 50}, exact, 1},
		"exactly steps and D, asked to be exact":                            {pgtest.Reading{Reads: 57, Steps: 50}, exact, 0},
		"live steps over the budget and its look-ahead row, dead room left": {pgtest.Reading{Reads: 105, Steps: 102}, row, 1},
		"live steps at the look-ahead row":                                  {pgtest.Reading{Reads: 101, Steps: 101}, row, 0},
	} {
		if got := pgtest.ScanReadFindings(c.r, c.row); len(got) != c.want {
			t.Errorf("%s: findings %q, want %d", name, got, c.want)
		}
	}

	company := sortgateTable(t)
	db := ownerConn(t)
	walk := pgtest.ShippedStatement(t, "testdata/sortgate.sql", "WalkItemsByNote")
	unjudged := pgtest.SortGateRow{
		Name: "no budget", Statement: walk, Named: map[string]any{"steps": int32(5)}, Tenant: company, Modes: []pgtest.PlanMode{pgtest.Custom},
		WantIndexes: []string{"idx_sortgate_note"}, StepsColumn: "n",
	}
	rec := &gateRecorder{TB: t}
	pgtest.CheckSortGateRow(rec, db, unjudged)
	if len(rec.findings) != 1 || !strings.Contains(rec.findings[0], "StepsColumn") {
		t.Errorf("findings %q, want one that refuses a step column with no ScanBudget or ScanAtLeast", rec.findings)
	}
}

// A plan over a table whose statistics do not describe it proves nothing: the gate refuses a table never analysed and one that grew after its
// last ANALYZE, and passes the table analysed after its seed.
func TestSortGate_RefusesAPlanOverStatisticsThatDoNotDescribeTheTable(t *testing.T) {
	t.Parallel()
	company := sortgateTable(t)
	db, owner := ownerConn(t), ownerConn(t)
	byName := pgtest.ShippedStatement(t, "testdata/sortgate.sql", "ListItemsByName")
	row := pgtest.SortGateRow{
		Name: "name:asc", Statement: byName, Tenant: company, Modes: []pgtest.PlanMode{pgtest.Custom}, WantIndexes: []string{"idx_sortgate_tenant_name"},
		Named: map[string]any{"tenant_id": company, "after_name": "", "after_id": "00000000-0000-0000-0000-000000000000", "page_limit": 51},
	}
	run := func() []string {
		rec := &gateRecorder{TB: t}
		pgtest.CheckSortGateRow(rec, db, row)
		return rec.findings
	}
	if got := run(); len(got) != 0 {
		t.Fatalf("the analysed table is refused: %v", got)
	}
	if _, err := owner.Exec(t.Context(), `INSERT INTO pgtest_sortgate.items (id, tenant_id, name, note, label)
		SELECT md5('later-' || g)::uuid, md5('company-1')::uuid, md5('later-name-' || g), md5('later-note-' || g), md5('later-label-' || g) FROM generate_series(1, 5000) g`); err != nil {
		t.Fatalf("grow: %v", err)
	}
	if got := run(); len(got) == 0 || !strings.Contains(strings.Join(got, "\n"), "the last ANALYZE saw") {
		t.Fatalf("a table that grew after its ANALYZE is not refused: %v", got)
	}
	opted := row
	opted.StaleStatsOK = "the walk reads the same entries under any statistics"
	optedRec := &gateRecorder{TB: t}
	pgtest.CheckSortGateRow(optedRec, db, opted)
	if len(optedRec.findings) != 0 {
		t.Fatalf("a row that states why its plan is statistics-independent is refused over stale statistics: %v", optedRec.findings)
	}
	pgtest.Analyze(t, owner, "pgtest_sortgate.items")
	if got := run(); len(got) != 0 {
		t.Fatalf("the table analysed again is refused: %v", got)
	}
	if _, err := owner.Exec(t.Context(), `CREATE TABLE pgtest_sortgate.fresh (id uuid PRIMARY KEY, tenant_id uuid NOT NULL); CREATE INDEX idx_sortgate_fresh ON pgtest_sortgate.fresh (tenant_id, id)`); err != nil {
		t.Fatalf("fresh: %v", err)
	}
	fresh := pgtest.SortGateRow{
		Name: "fresh", Statement: pgtest.ShippedStatement(t, "testdata/sortgate.sql", "ListFreshByTenant"), Tenant: company, Modes: []pgtest.PlanMode{pgtest.Custom},
		WantIndexes: []string{"idx_sortgate_fresh"}, Named: map[string]any{"tenant_id": company},
	}
	gate := func() string {
		rec := &gateRecorder{TB: t}
		pgtest.CheckSortGateRow(rec, db, fresh)
		return strings.Join(rec.findings, "\n")
	}
	if got := gate(); !strings.Contains(got, "pgtest_sortgate.fresh is read by the plan but this test never seeded and analysed it") {
		t.Fatalf("a table the test never recorded is not refused: %s", got)
	}
	pgtest.Seeded(t, owner, "pgtest_sortgate.fresh")
	if got := gate(); !strings.Contains(got, "pgtest_sortgate.fresh was never analysed") {
		t.Fatalf("a table never analysed is not refused: %s", got)
	}
}

// What the gate may trust is what its own test seeded and analysed, and nothing it merely finds analysed: another test's table, a table
// vacuumed and never analysed, a table of the same name in another schema, and a table reached only through a Bitmap Index Scan or a SubPlan.
func TestStaleStatistics_TrustsOnlyWhatTheTestSeededAndAnalysed(t *testing.T) {
	t.Parallel()
	sortgateTable(t)
	owner, db := ownerConn(t), ownerConn(t)
	ctx := t.Context()
	for _, stmt := range []string{
		`CREATE TABLE pgtest_sortgate.others (id uuid PRIMARY KEY, tenant_id uuid NOT NULL)`,
		`INSERT INTO pgtest_sortgate.others SELECT md5('o' || g)::uuid, md5('c')::uuid FROM generate_series(1, 300) g`,
		`CREATE TABLE pgtest_sortgate.vacuumed (id uuid PRIMARY KEY, tenant_id uuid NOT NULL)`,
		`INSERT INTO pgtest_sortgate.vacuumed SELECT md5('v' || g)::uuid, md5('c')::uuid FROM generate_series(1, 300) g`,
		`CREATE SCHEMA pgtest_sortgate_twin`,
		`CREATE TABLE pgtest_sortgate_twin.items (id uuid PRIMARY KEY, tenant_id uuid NOT NULL, name text NOT NULL)`,
		`INSERT INTO pgtest_sortgate_twin.items SELECT md5('t' || g)::uuid, md5('c')::uuid, 'n' FROM generate_series(1, 300) g`,
		`ANALYZE pgtest_sortgate_twin.items`,
		`ANALYZE pgtest_sortgate.others`, // analysed, by someone who is not this test's seed
		`VACUUM pgtest_sortgate.vacuumed`,
	} {
		if _, err := owner.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	t.Cleanup(func() { _, _ = owner.Exec(context.WithoutCancel(ctx), `DROP SCHEMA pgtest_sortgate_twin CASCADE`) })
	pgtest.Seeded(t, owner, "pgtest_sortgate.vacuumed")
	plan := func(node string) string { return `[{"Plan": ` + node + `}]` }
	scan := func(schema, rel string) string {
		return `{"Node Type": "Seq Scan", "Relation Name": "` + rel + `", "Schema": "` + schema + `"}`
	}
	for name, tc := range map[string]struct{ plan, want string }{
		"an analysed table of no seed of this test": {plan(scan("pgtest_sortgate", "others")), "pgtest_sortgate.others is read by the plan but this test never seeded"},
		"a table vacuumed and never analysed":       {plan(scan("pgtest_sortgate", "vacuumed")), "pgtest_sortgate.vacuumed was vacuumed but never analysed"},
		"the same name in another schema":           {plan(scan("pgtest_sortgate_twin", "items")), "pgtest_sortgate_twin.items is read by the plan but this test never seeded"},
		"a table named only by a Bitmap Index Scan": {plan(`{"Node Type": "Bitmap Index Scan", "Index Name": "idx_sortgate_tenant_name"}`), ""},
		"a table read by a SubPlan": {
			plan(`{"Node Type": "Result", "Plans": [` + scan("pgtest_sortgate", "others") + `]}`), "pgtest_sortgate.others is read by the plan but this test never seeded"},
	} {
		got := strings.Join(pgtest.StaleStatistics(t, db, tc.plan), "\n")
		if tc.want == "" {
			if got != "" {
				t.Errorf("%s: refused though items is this test's own seed: %s", name, got)
			}
			continue
		}
		if !strings.Contains(got, tc.want) {
			t.Errorf("%s: findings %q, want %q", name, got, tc.want)
		}
	}
	other := `[{"Plan": {"Node Type": "Bitmap Index Scan", "Index Name": "others_pkey"}}]`
	if got := pgtest.StaleStatistics(t, db, other); len(got) == 0 || !strings.Contains(got[0], "pgtest_sortgate.others is read by the plan") {
		t.Errorf("a table reached only through the Bitmap Index Scan of its index is not refused: %v", got)
	}
}

// A walk with no residual keeps every entry it reads, so it stops at its page, whatever the budget it is allowed: the row states PageReads (the
// row's own page_size argument, a page and its look-ahead row) and a walk that read on to the budget fails it, which the budget alone (1,000) would pass.
func TestScanReadFindings_HoldsAWalkWithNoResidualToItsPage(t *testing.T) {
	t.Parallel()
	row := pgtest.SortGateRow{Name: "r", Named: map[string]any{"scan_budget": int32(1000), "page_size": int32(51)}, ScanBudget: 1000, PageReads: 51}
	for reads, wantFindings := range map[int64]int{1: 0, 51: 0, 52: 1, 1001: 1} {
		if got := pgtest.ScanReadFindings(pgtest.Reading{Reads: reads}, row); len(got) != wantFindings {
			t.Errorf("%d reads of a walk held to a page of 51: findings %q, want %d", reads, got, wantFindings)
		}
	}
	other := row
	other.PageReads = 50
	if got := pgtest.ScanReadFindings(pgtest.Reading{Reads: 10}, other); len(got) != 1 || !strings.Contains(got[0], "page_size") {
		t.Errorf("a PageReads that is not the row's page_size argument: findings %q, want one naming page_size", got)
	}
}

// A walk answers the rows it read, flagged matched or not, and returns the row it stopped at even when nothing matched: MinRows is met by that row alone,
// so a row whose seed puts no match within the walk would pass it. MinMatched counts the rows flagged matched, which is what "the seed matches" means.
func TestSortGate_MinMatchedCountsTheRowsTheWalkMatched(t *testing.T) {
	t.Parallel()
	company := sortgateTable(t)
	db := ownerConn(t)
	st := pgtest.ShippedStatement(t, "testdata/sortgate.sql", "ListItemsWithAMatchedFlag")
	run := func(label string, row pgtest.SortGateRow) []string {
		row.Statement, row.Tenant = st, company
		args := st.Args(t, nil, map[string]any{"tenant_id": company, "label": label})
		rec := &gateRecorder{TB: t}
		pgtest.CheckMinRows(rec, db, row, args)
		return rec.findings
	}
	if got := run("", pgtest.SortGateRow{Name: "none match", MinRows: 1}); len(got) != 0 {
		t.Fatalf("20 rows are returned though none matches, MinRows 1 is met: %v", got)
	}
	if got := run("", pgtest.SortGateRow{Name: "none match", MinMatched: 1}); len(got) != 1 || !strings.Contains(got[0], "matched") {
		t.Fatalf("no row matches, MinMatched 1 must refuse: %v", got)
	}
	if got := run("g", pgtest.SortGateRow{Name: "some match", MinMatched: 1}); len(got) != 0 {
		t.Fatalf("rows match, MinMatched 1 is met: %v", got)
	}
}

// Review m3: Seeded no longer trusts its caller. Statistics written before the test began (another test's ANALYZE
// ANALYZE) are refused with the transaction that wrote them; the test's own ANALYZE after its start is accepted; a table with no statistics at all is
// left to the gate that plans over it.
func TestSeeded_RefusesStatisticsAnotherTestWrote(t *testing.T) {
	t.Parallel()
	sortgateTable(t) // the schema
	owner := ownerConn(t)
	ctx := t.Context()
	for _, stmt := range []string{
		`CREATE TABLE pgtest_sortgate.claimed (id uuid PRIMARY KEY, tenant_id uuid NOT NULL)`,
		`INSERT INTO pgtest_sortgate.claimed SELECT md5('k' || g)::uuid, md5('c')::uuid FROM generate_series(1, 300) g`,
		`CREATE TABLE pgtest_sortgate.unanalysed (id uuid PRIMARY KEY, tenant_id uuid NOT NULL)`,
		`ANALYZE pgtest_sortgate.claimed`, // before this test "began": somebody else's
	} {
		if _, err := owner.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	t.Cleanup(func() {
		_, _ = owner.Exec(context.WithoutCancel(ctx), `DROP TABLE pgtest_sortgate.claimed, pgtest_sortgate.unanalysed`)
	})
	pgtest.RecordStart(t, owner)
	got, err := pgtest.ClaimFinding(ctx, owner, t.Name(), "pgtest_sortgate.claimed")
	if err != nil || !strings.Contains(got, "before this test began") {
		t.Fatalf("statistics written before the test are not refused: %q, %v", got, err)
	}
	if got, err = pgtest.ClaimFinding(ctx, owner, t.Name(), "pgtest_sortgate.unanalysed"); err != nil || got != "" {
		t.Fatalf("a table with no statistics is judged by the gate, not here: %q, %v", got, err)
	}
	if _, err := owner.Exec(ctx, `ANALYZE pgtest_sortgate.claimed`); err != nil {
		t.Fatal(err)
	}
	if got, err = pgtest.ClaimFinding(ctx, owner, t.Name(), "pgtest_sortgate.claimed"); err != nil || got != "" {
		t.Fatalf("the test's own ANALYZE is refused: %q, %v", got, err)
	}
}

// Review n1: LoopFindings judges the loops of the probe node (a probe that finds nothing reads nothing, so only its loops count it), by an upper bound or
// exactly, and refuses a plan that never reads the index it names.
func TestLoopFindings_CountsTheProbesOfAnIndex(t *testing.T) {
	t.Parallel()
	plan := `[{"Plan": {"Node Type": "Limit", "Plans": [{"Node Type": "Index Only Scan", "Index Name": "idx_probe", "Actual Loops": 2500}]}}]`
	for name, tc := range map[string]struct {
		bound pgtest.LoopBound
		want  string
	}{
		"within its bound": {pgtest.LoopBound{Index: "idx_probe", AtMost: 2500}, ""},
		"over its bound":   {pgtest.LoopBound{Index: "idx_probe", AtMost: 2000}, "probed 2500 times, more than the 2000"},
		"not exactly":      {pgtest.LoopBound{Index: "idx_probe", Exactly: 2000}, "probed 2500 times, not the 2000"},
		"exactly":          {pgtest.LoopBound{Index: "idx_probe", Exactly: 2500}, ""},
		"another index":    {pgtest.LoopBound{Index: "idx_other", AtMost: 10}, "no node of the plan reads idx_other"},
	} {
		got := strings.Join(pgtest.LoopFindings(t, plan, tc.bound), "\n")
		if tc.want == "" && got != "" || !strings.Contains(got, tc.want) {
			t.Errorf("%s: findings %q, want %q", name, got, tc.want)
		}
	}
}
