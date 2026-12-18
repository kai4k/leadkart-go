//go:build integration

package pgtest

import (
	"fmt"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
)

// userReadsSQL is the rows the transaction's own statements read so far, as the server counted them: the entries returned by every user
// index (idx_tup_read, for a plain, an index-only and a bitmap index scan alike) and the tuples returned by every user table's sequential
// scan (seq_tup_read). The counters are the transaction's pending ones (what pg_stat_get_xact_* answers), exact integers: no per-loop
// rounding, no flush to wait for. Deliberately not counted: the heap work behind a counted entry (the fetch that follows an index entry,
// a HOT chain's hops, every tuple of a lossy bitmap page) is the same row, not another read; and the catalogs are left out. Reads made by
// parallel workers are in their own backends' counters, which is why [ReadsUnder] refuses a plan with a Gather.
const userReadsSQL = `SELECT coalesce(sum(pg_stat_get_xact_tuples_returned(c.oid)), 0)::bigint
FROM   pg_class c
JOIN   pg_namespace n ON n.oid = c.relnamespace
WHERE  c.relkind IN ('r', 'p', 'i', 'm')
AND    n.nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast')`

// ReadsUnder runs s once as the company tenantID sees it, in a rolled-back transaction of db, and answers the plan EXPLAIN (ANALYZE) gave and
// the index entries and heap tuples the statement's execution really read, from the transaction's own counters. Planning reads a few index
// entries too (the planner probes an index's end for a range it cannot place in its histogram), so the plan alone is explained before and
// after the execution and its reads taken off: what is answered is the execution's. The two plan-only explains must read the same (a
// probe that killed a dead entry would make the second cheaper, and the subtraction wrong); when they differ the measurement fails.
// A plan with a Gather or Gather Merge fails it too: the workers' reads are not in this transaction's counters.
func ReadsUnder(t testing.TB, db Beginner, tenantID string, mode PlanMode, s Statement, args []any) (plan string, reads int64) {
	t.Helper()
	ctx := t.Context()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatalf("pgtest: reads: begin: %v", err)
		return "", 0
	}
	defer func() {
		if rerr := tx.Rollback(ctx); rerr != nil {
			t.Fatalf("pgtest: reads: rollback: %v", rerr)
		}
	}()
	rlstest.SetSessionTenant(t, ctx, tx, tenantID)
	count := func() int64 {
		var n int64
		if err := tx.QueryRow(ctx, userReadsSQL).Scan(&n); err != nil {
			t.Fatalf("pgtest: reads: counters: %v", err)
		}
		return n
	}
	explain, analyze := s.Plan, s.Analyze
	if mode == Generic {
		explain, analyze = s.GenericPlan, s.GenericAnalyze
	}
	start := count()
	if _, err := explain(ctx, tx, args...); err != nil {
		t.Fatalf("pgtest: reads: plan: %v", err)
	}
	planned := count()
	if plan, err = analyze(ctx, tx, args...); err != nil {
		t.Fatalf("pgtest: reads: analyze: %v", err)
	}
	ran := count()
	if _, err := explain(ctx, tx, args...); err != nil {
		t.Fatalf("pgtest: reads: plan again: %v", err)
	}
	replanned := count()
	if before, after := planned-start, replanned-ran; before != after {
		t.Errorf("pgtest: reads: planning read %d entries before the execution and %d after it: the planning reads cannot be taken off exactly", before, after)
	}
	parallel := false
	ParsePlan(t, plan).Walk(func(n PlanNode) { parallel = parallel || n.NodeType == "Gather" || n.NodeType == "Gather Merge" })
	if parallel {
		t.Errorf("pgtest: reads: the plan has a Gather: reads made by parallel workers are in their own backends' counters, not this transaction's, so the count would be the leader's share only; a list read is never parallel:\n%s", plan)
	}
	return plan, (ran - planned) - (planned - start)
}

// ScanReadFindings judges the rows a statement really read ([ReadsUnder]) against the row's list scan budget: at most the budget and the one
// look-ahead row (and the dead entries the row says its seed left), and, when the row asks for the proof that its seed spends the budget, at
// least ScanAtLeast. The row's `scan_budget` argument must be the budget it states.
func ScanReadFindings(reads int64, row SortGateRow) []string {
	var out []string
	if row.ScanBudget > 0 {
		if got, ok := row.Named["scan_budget"]; !ok || fmt.Sprint(got) != fmt.Sprint(row.ScanBudget) {
			return []string{fmt.Sprintf("ScanBudget %d is not the row's scan_budget argument (%v): the bound is read from the statement's own arguments", row.ScanBudget, got)}
		}
	}
	if row.ScanBudget > 0 && reads > int64(row.ScanBudget)+1+int64(row.DeadEntries) {
		out = append(out, fmt.Sprintf("the statement read %d rows (index entries and heap tuples, counted by the server), over the scan budget of %d, its look-ahead row and the %d dead entries the seed left", reads, row.ScanBudget, row.DeadEntries))
	}
	if row.ScanAtLeast > 0 && reads < int64(row.ScanAtLeast) {
		out = append(out, fmt.Sprintf("the statement read %d rows, under the %d the seed must make it read (a seed too small to spend the budget proves nothing)", reads, row.ScanAtLeast))
	}
	return out
}
