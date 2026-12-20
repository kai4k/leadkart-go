//go:build integration

// arch-test:raw-sql-reason — measures the buffer and index reads a statement causes: the pg_stat counters and the transaction
//   settings that make the measurement repeatable ARE the subject.

package pgtest

import (
	"fmt"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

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

// Reading is what [ReadsUnder] measured: the plan, the rows the execution read as the server counted them, and, when the statement carries its
// own step count in a column, that count taken in the same transaction.
type Reading struct {
	Plan  string
	Reads int64
	Steps int64
	// PlanReads is what planning the statement read (the endpoint probes the planner makes), which Reads does not include.
	PlanReads int64
}

// ReadsUnder runs s once as the company tenantID sees it, in a rolled-back transaction of db, and answers the plan EXPLAIN (ANALYZE) gave and
// the index entries and heap tuples the statement's execution really read, from the transaction's own counters. Planning reads a few index
// entries too (the planner probes an index's end for a range it cannot place in its histogram), so the plan alone is explained before and
// after the execution and its reads taken off: what is answered is the execution's. The two plan-only explains must read the same (a
// probe that killed a dead entry would make the second cheaper, and the subtraction wrong); when they differ the measurement fails.
// A plan with a Gather or Gather Merge fails it too: the workers' reads are not in this transaction's counters.
func ReadsUnder(t testing.TB, db Beginner, tenantID string, mode PlanMode, s Statement, args []any, stepsColumn string) Reading {
	t.Helper()
	ctx := t.Context()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatalf("pgtest: reads: begin: %v", err)
		return Reading{}
	}
	defer func() {
		if rerr := tx.Rollback(ctx); rerr != nil {
			t.Fatalf("pgtest: reads: rollback: %v", rerr)
		}
	}()
	// one snapshot for the plan runs, the execution and the step count, so the steps are those of the rows the reads were counted on
	if _, err := tx.Exec(ctx, "SET TRANSACTION ISOLATION LEVEL REPEATABLE READ"); err != nil {
		t.Fatalf("pgtest: reads: isolation: %v", err)
	}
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
	plan, err := analyze(ctx, tx, args...)
	if err != nil {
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
	r := Reading{Plan: plan, Reads: (ran - planned) - (planned - start), PlanReads: planned - start}
	if stepsColumn != "" {
		r.Steps = stepsOf(t, tx, s, args, stepsColumn)
	}
	return r
}

// stepsOf runs s in tx under a custom plan (the plan production runs) and answers the step count its rows carry in column.
func stepsOf(t testing.TB, tx pgx.Tx, s Statement, args []any, column string) int64 {
	t.Helper()
	ctx := t.Context()
	if _, err := tx.Exec(ctx, "SET LOCAL plan_cache_mode = force_custom_plan"); err != nil {
		t.Fatalf("pgtest: steps: %v", err)
	}
	rows, err := tx.Query(ctx, s.SQL, args...)
	if err != nil {
		t.Fatalf("pgtest: steps: run: %v", err)
	}
	defer rows.Close()
	at := -1
	for i, d := range rows.FieldDescriptions() {
		if d.Name == column {
			at = i
		}
	}
	if at < 0 {
		t.Fatalf("pgtest: steps: the statement has no column %q", column)
	}
	var steps int64
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			t.Fatalf("pgtest: steps: read: %v", err)
		}
		var n int64
		switch v := vals[at].(type) {
		case int64:
			n = v
		case int32:
			n = int64(v)
		default:
			t.Fatalf("pgtest: steps: column %q is %T, want an integer", column, vals[at])
		}
		steps = max(steps, n)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("pgtest: steps: read: %v", err)
	}
	return steps
}

// ScanReadFindings judges the rows a statement really read ([ReadsUnder]) against the row's list scan budget: at most the budget and the one
// look-ahead row (and the dead entries the row says its seed left), and, when the row asks for the proof that its seed spends the budget, at
// least ScanAtLeast. The row's `scan_budget` argument must be the budget it states.
func ScanReadFindings(r Reading, row SortGateRow) []string {
	reads := r.Reads
	var out []string
	if row.ScanBudget > 0 {
		if got, ok := row.Named["scan_budget"]; !ok || fmt.Sprint(got) != strconv.Itoa(row.ScanBudget) {
			return []string{fmt.Sprintf("ScanBudget %d is not the row's scan_budget argument (%v): the bound is read from the statement's own arguments", row.ScanBudget, got)}
		}
	}
	if row.PageReads > 0 {
		if got, ok := row.Named["page_size"]; !ok || fmt.Sprint(got) != strconv.Itoa(row.PageReads) {
			return []string{fmt.Sprintf("PageReads %d is not the row's page_size argument (%v): the bound is read from the statement's own arguments", row.PageReads, got)}
		}
		if reads > int64(row.PageReads)+int64(row.DeadEntries) {
			out = append(out, fmt.Sprintf("the statement read %d rows with no residual to drop any, over its page of %d (and the %d dead entries the seed left): it did not stop at the page", reads, row.PageReads, row.DeadEntries))
		}
	}
	if row.ScanBudget > 0 && reads > int64(row.ScanBudget)+1+int64(row.DeadEntries) {
		out = append(out, fmt.Sprintf("the statement read %d rows (index entries and heap tuples, counted by the server), over the scan budget of %d, its look-ahead row and the %d dead entries the seed left", reads, row.ScanBudget, row.DeadEntries))
	}
	if row.StepsColumn != "" {
		if row.ScanBudget > 0 && r.Steps > int64(row.ScanBudget)+1 {
			out = append(out, fmt.Sprintf("the walk stepped %d live entries, over the scan budget of %d and its look-ahead row", r.Steps, row.ScanBudget))
		}
		if row.DeadEntriesExact && reads != r.Steps+int64(row.DeadEntries) {
			out = append(out, fmt.Sprintf("the statement read %d rows, want exactly its %d steps and the %d dead entries the seed left (a pin that failed lets them be killed)", reads, r.Steps, row.DeadEntries))
		}
		if reads < r.Steps {
			out = append(out, fmt.Sprintf("the statement read %d rows, fewer than the %d steps it says it walked: the count missed reads", reads, r.Steps))
		}
		if reads > r.Steps+int64(row.DeadEntries) {
			out = append(out, fmt.Sprintf("the statement read %d rows for %d steps and %d dead entries the seed left: a step read more than one entry", reads, r.Steps, row.DeadEntries))
		}
	}
	if row.ScanAtLeast > 0 && reads < int64(row.ScanAtLeast) {
		out = append(out, fmt.Sprintf("the statement read %d rows, under the %d the seed must make it read (a seed too small to spend the budget proves nothing)", reads, row.ScanAtLeast))
	}
	return out
}

// requestReadsSQL is the entries every index of a table has returned and the tuples its sequential scans have, as the server's cumulative counters
// stand once the connections that counted them have flushed.
const requestReadsSQL = `SELECT (coalesce((SELECT sum(idx_tup_read) FROM pg_stat_user_indexes WHERE relid = $1::regclass), 0)
              + coalesce((SELECT sum(seq_tup_read) FROM pg_stat_user_tables WHERE relid = $1::regclass), 0))::bigint`

// RequestReads runs fn, one request of a reader that uses only the pool one (a pool of ONE connection: the connection that counts is the connection that
// flushes), and answers the index entries and sequentially scanned tuples table's statements read in all, every statement and every transaction of the
// request together: the delta of the server's counters (pg_stat_force_next_flush makes the connection publish its own before each reading). It is the
// measure of what a whole request costs, as ReadsUnder is of one statement; nothing else may touch the table meanwhile.
func RequestReads(t testing.TB, one *pgxpool.Pool, table string, fn func()) int64 {
	t.Helper()
	ctx := t.Context()
	if got := one.Config().MaxConns; got != 1 {
		t.Fatalf("pgtest.RequestReads: the pool has %d connections, want 1", got)
		return 0
	}
	count := func() int64 {
		if _, err := one.Exec(ctx, `SELECT pg_stat_force_next_flush()`); err != nil {
			t.Fatalf("pgtest.RequestReads: flush: %v", err)
		}
		var n int64
		if err := one.QueryRow(ctx, requestReadsSQL, table).Scan(&n); err != nil {
			t.Fatalf("pgtest.RequestReads: counters: %v", err)
		}
		return n
	}
	before := count()
	fn()
	return count() - before
}
