//go:build integration

package pgtest

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
)

// PlanMode is the plan a statement is gated under: the custom plan a parameterised pgx query gets on
// its first executions, or the generic plan a cached prepared statement settles on.
type PlanMode string

// The two plan modes. A reader that runs pg.Transactor.JoinTxPgxTenantCustomPlans is gated Custom;
// every other reader, the all-tenant scans included, Custom and Generic (ADR 0089, list sort and filter).
const (
	Custom  PlanMode = "custom"
	Generic PlanMode = "generic"
)

// SortGateRow is one offered sort (or one null segment) of a list: the shipped statement and its
// arguments, the company it is planned under, the plan modes its reader runs, the exact indexes the
// plan reads and the exact number of Sort nodes it holds. A row with WantSorts above 0 states
// SortBound, the rows the sort can see ("one page per member"); there is no boolean bypass, and the gate proves the bound: every
// table read beneath a Sort must sit under a Limit, so a label cannot bound a sort of rows that grow with the data.
type SortGateRow struct {
	Name        string
	Statement   Statement
	Positional  []any
	Named       map[string]any
	Tenant      string
	Modes       []PlanMode
	WantIndexes []string
	WantSorts   int
	// SortBound says in words what the sort sees; SortRows is the number: the most rows the scans under any Sort read (rows
	// answered plus rows removed by filter or index recheck), measured by EXPLAIN (ANALYZE) on the row's seed. It is at most
	// [SortRowsCeiling] (one page and its look-ahead row). A row states one bound: SortRows, Merged or Search; the LIMIT rule (no
	// table read under a counted Sort without a Limit) holds for all three.
	SortBound string
	SortRows  int
	// Merged is the bound of a Sort that merges the page-bounded walks of several parties (a rep's customers, the suppliers a text names).
	Merged *MergedWalks
	// Search is the bound of a Sort over the keys of a capped search read (the interim of LF-SB, which replaces it with a budgeted walk of
	// the sort's own index and no Sort).
	Search *CappedSearch
	// WantIndexCond names, for an index of WantIndexes, text its Index Cond must carry on some node of the plan: the keyset of a walk
	// ("ROW(received_on, id) <") is the bound that makes the read stop at the page, and a keyset the planner turned into a Filter reads the
	// index from its start and drops rows.
	WantIndexCond map[string]string
	// PlanChecks run on every plan the row is gated under, for the facts only the row's own list knows (a probe of a unique key, the
	// shape of a recursive walk); each reports through t.
	PlanChecks []func(t testing.TB, mode PlanMode, plan string)
	// MinRows, when above 0, is the rows the statement must return under the gate's seed: a shape that reads nothing proves nothing
	// about its plan (a number outside the scope it names). A shape that is meant to match nothing leaves it 0.
	MinRows int
	// ScanBudget, when above 0, is the LIST SCAN BUDGET of the row's statement: the rows its scans may read in all, counted by the server (ReadsUnder: index entries and heap tuples, exact, from the transaction's own counters; the older plan-based reading, kept as ScanFindings, summed per-loop rounded averages), once, measured by EXPLAIN (ANALYZE)
	// on the row's seed as the rows each scan answered plus the ones its filter and index recheck removed, over its loops. It must be the row's own
	// `scan_budget` argument (the bound is read from the statement's arguments, never copied), and the walk may read one row more (the look-ahead
	// row that says the index goes on). A row states it with a seed where a residual filter matches nothing, so the walk spends the whole budget:
	// a walk whose index serves one filter while the rest drop rows under its LIMIT reads the table and fails here.
	ScanBudget int
	// ScanAtLeast, when above 0, is the rows the scans must read at least under ScanBudget: the proof that the seed spends the budget, not a table
	// too small to reach it.
	ScanAtLeast int
}

// SortRowsCeiling is the most rows the scans under a counted Sort may read: one page of a list (50) and its look-ahead row.
const SortRowsCeiling = 51

// MergedWalks bounds a Sort that merges Parties walks of the list's own index, each under a Limit of one page: it reads at most
// Parties × [SortRowsCeiling] rows. Parties is the number of parties the row's arguments name; MaxParties is the code constant that caps
// that number for the read (the gate fails a row over it), referenced from the code, never copied.
type MergedWalks struct {
	Parties, MaxParties int
}

// CappedSearch bounds a Sort over the keys of a text search the caller caps: each of Arms key arms (a number prefix, a reference
// prefix) reads at most ScanCap index rows and keeps KeyLimit keys, and each of Parties matched parties walks one page (the row's
// row_limit). ScanCap and KeyLimit are the code's constants and must be the row's own scan_cap and key_limit arguments, so a bound
// cannot outgrow the statement's arguments; Parties is capped by MaxParties as in [MergedWalks].
type CappedSearch struct {
	Arms, ScanCap, KeyLimit, Parties, MaxParties int
}

// sortBound is the rows the scans under a counted Sort may read, or why the row states no usable bound.
func (r SortGateRow) sortBound() (int, error) {
	stated := 0
	for _, b := range []bool{r.SortRows != 0, r.Merged != nil, r.Search != nil} {
		if b {
			stated++
		}
	}
	switch {
	case stated != 1:
		return 0, fmt.Errorf("states %d bounds (SortRows, Merged, Search); a row states one", stated)
	case r.Merged != nil:
		m := r.Merged
		if m.Parties < 1 || m.Parties > m.MaxParties {
			return 0, fmt.Errorf("Merged.Parties %d must be between 1 and its code cap %d", m.Parties, m.MaxParties)
		}
		return m.Parties * SortRowsCeiling, nil
	case r.Search != nil:
		s := r.Search
		if s.Arms < 1 || s.Parties < 0 || s.Parties > s.MaxParties {
			return 0, fmt.Errorf("Search wants at least 1 arm and 0..%d parties (Arms %d, Parties %d)", s.MaxParties, s.Arms, s.Parties)
		}
		for key, want := range map[string]int{"scan_cap": s.ScanCap, "key_limit": s.KeyLimit} {
			got, ok := r.Named[key]
			if !ok || fmt.Sprint(got) != fmt.Sprint(want) || want < 1 {
				return 0, fmt.Errorf("Search %s %d is not the row's %s argument (%v): the bound is read from the statement's own arguments", key, want, key, got)
			}
		}
		page := SortRowsCeiling
		if rl, ok := r.Named["row_limit"]; ok {
			if _, err := fmt.Sscan(fmt.Sprint(rl), &page); err != nil || page < 1 {
				return 0, fmt.Errorf("Search row_limit %v is not a number of rows", rl)
			}
		}
		return s.Arms*(s.ScanCap+s.KeyLimit) + s.Parties*page, nil
	case r.SortRows < 1 || r.SortRows > SortRowsCeiling:
		return 0, fmt.Errorf("SortRows %d must be between 1 and %d (a page and its look-ahead row)", r.SortRows, SortRowsCeiling)
	}
	return r.SortRows, nil
}

// SortGate runs a list's plan gates from one table: per row and mode it plans the statement under
// the row's company (each in its own rolled-back transaction, as [Statement.PlanBoth] does) and
// requires exactly the row's indexes, no Seq Scan, exactly WantSorts Sort nodes (Sort and
// Incremental Sort alike) and, under each, only rows a Limit bounded.
//
// Each plan runs with only the row's company set (`app.tenant_id`). A platform-scope (all-tenant)
// reader is gated by passing a db whose session already holds `app.is_platform` (a connection set
// with rlstest.SetSessionPlatform; the row's Tenant stays the anchor company), so the plan is the one
// the all-tenant reader gets.
func SortGate(t *testing.T, db Beginner, rows []SortGateRow) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.Name, func(t *testing.T) {
			checkSortGateRow(t, db, row)
		})
	}
}

// checkSortGateRow reports each way one row's plans miss it through t.Errorf, naming the row.
func checkSortGateRow(t testing.TB, db Beginner, row SortGateRow) {
	t.Helper()
	if len(row.Modes) == 0 {
		t.Errorf("SortGate %s: states no plan mode (Custom for a JoinTxPgxTenantCustomPlans reader, else Custom and Generic)", row.Name)
		return
	}
	if row.WantSorts > 0 && row.SortBound == "" {
		t.Errorf("SortGate %s: WantSorts %d names no SortBound (the rows the sort can see)", row.Name, row.WantSorts)
		return
	}
	if row.WantSorts > 0 {
		if _, err := row.sortBound(); err != nil {
			t.Errorf("SortGate %s: %v", row.Name, err)
			return
		}
	} else if row.Merged != nil || row.Search != nil {
		t.Errorf("SortGate %s: states a Merged or Search bound but WantSorts 0 (the bound is for a counted Sort)", row.Name)
		return
	}
	want := slices.Sorted(slices.Values(row.WantIndexes))
	if want == nil {
		want = []string{}
	}
	for i := 1; i < len(want); i++ {
		if want[i] == want[i-1] {
			t.Errorf("SortGate %s: WantIndexes names %s twice (a plan reads each index once in this list)", row.Name, want[i])
			return
		}
	}
	args := row.Statement.Args(t, row.Positional, row.Named)
	checkMinRows(t, db, row, args)
	for _, mode := range row.Modes {
		if mode != Custom && mode != Generic {
			t.Errorf("SortGate %s: unknown plan mode %q", row.Name, mode)
			continue
		}
		plan := planUnder(t, db, row.Tenant, mode, row.Statement, args)
		if got := IndexNames(plan); !slices.Equal(got, want) {
			t.Errorf("SortGate %s: %s plan reads %v, want %v:\n%s", row.Name, mode, got, want, plan)
		}
		for _, index := range slices.Sorted(maps.Keys(row.WantIndexCond)) {
			if !slices.Contains(row.WantIndexes, index) {
				t.Errorf("SortGate %s: WantIndexCond names %s, which WantIndexes does not", row.Name, index)
				continue
			}
			found := false
			ParsePlan(t, plan).Walk(func(n PlanNode) {
				found = found || (n.IndexName == index && strings.Contains(n.IndexCond, row.WantIndexCond[index]))
			})
			if !found {
				t.Errorf("SortGate %s: %s plan has %q in no Index Cond of %s (read as a Filter, the read starts at the index's beginning):\n%s", row.Name, mode, row.WantIndexCond[index], index, plan)
			}
		}
		for _, check := range row.PlanChecks {
			check(t, mode, plan)
		}
		seq, sorts := 0, 0
		ParsePlan(t, plan).Walk(func(n PlanNode) {
			switch n.NodeType {
			case "Seq Scan":
				seq++
			case "Sort", "Incremental Sort":
				sorts++
			}
		})
		if seq > 0 {
			t.Errorf("SortGate %s: %s plan has a Seq Scan:\n%s", row.Name, mode, plan)
		}
		if sorts != row.WantSorts {
			t.Errorf("SortGate %s: %s plan has %d Sort node(s), want %d:\n%s", row.Name, mode, sorts, row.WantSorts, plan)
		}
		if row.WantSorts > 0 {
			root := ParsePlan(t, plan)
			root.Walk(func(n PlanNode) {
				if n.NodeType != "Sort" && n.NodeType != "Incremental Sort" {
					return
				}
				if reads := unboundedReads(root, n); len(reads) > 0 {
					t.Errorf("SortGate %s: %s plan sorts rows no LIMIT bounds (%s; stated bound %q):\n%s", row.Name, mode, strings.Join(reads, ", "), row.SortBound, plan)
				}
			})
		}
		if row.ScanBudget > 0 || row.ScanAtLeast > 0 {
			_, reads := ReadsUnder(t, db, row.Tenant, mode, row.Statement, args)
			for _, f := range ScanReadFindings(reads, row) {
				t.Errorf("SortGate %s: %s", row.Name, f)
			}
		}
		if sorts > 0 && sorts == row.WantSorts {
			for _, f := range readFindings(t, AnalyzeUnder(t, db, row.Tenant, mode, row.Statement, args), row) {
				t.Errorf("SortGate %s: %s", row.Name, f)
			}
		}
	}
}

// planUnder plans s in mode in its own transaction of db scoped to tenantID, rolled back.
func planUnder(t testing.TB, db Beginner, tenantID string, mode PlanMode, s Statement, args []any) string {
	t.Helper()
	ctx := t.Context()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatalf("pgtest: plan: begin: %v", err)
		return ""
	}
	rlstest.SetSessionTenant(t, ctx, tx, tenantID)
	plan := func(tx pgx.Tx) (string, error) { return s.Plan(ctx, tx, args...) }
	if mode == Generic {
		plan = func(tx pgx.Tx) (string, error) { return s.GenericPlan(ctx, tx, args...) }
	}
	got, err := plan(tx)
	if rerr := tx.Rollback(ctx); rerr != nil {
		t.Fatalf("pgtest: plan: rollback: %v", rerr)
	}
	if err != nil {
		t.Fatalf("pgtest: plan: %s plan: %v", mode, err)
	}
	return got
}

// unboundedReads names the table reads beneath the Sort node s that no Limit node bounds: a Sort that sees only what a LIMIT
// cut (one page of each of its members, the matches a capped key read returned) is bounded by the plan itself, and SortBound
// is the sentence that says by how much. A scan of a table that reaches the Sort with no Limit between them (a company's rows,
// a customer's history) is a Sort over a set that grows with the data, whatever label the row gives it. A CTE Scan is followed
// into the CTE's own plan (an InitPlan of the query, found from root): the rows it answers are the rows the Sort sees. What a
// SubPlan or another InitPlan reads feeds a value, not the sorted rows, and is not counted.
func unboundedReads(root, s PlanNode) []string {
	var out []string
	var visit func(n PlanNode, limited, body bool)
	visit = func(n PlanNode, limited, body bool) {
		if !body && (n.Parent == "SubPlan" || n.Parent == "InitPlan") {
			return
		}
		limited = limited || n.NodeType == "Limit"
		if n.Relation != "" && !limited {
			out = append(out, n.NodeType+" on "+n.Relation)
		}
		if n.NodeType == "CTE Scan" {
			root.Walk(func(c PlanNode) {
				if c.SubplanName == "CTE "+n.CTEName {
					visit(c, limited, true)
				}
			})
		}
		for _, c := range n.Plans {
			visit(c, limited, false)
		}
	}
	for _, c := range s.Plans {
		visit(c, false, false)
	}
	return out
}

// rowsUnder runs s as the company tenantID sees it, in a transaction rolled back, and counts the rows it returns. A failure
// comes back as an error (the transaction is rolled back on every path, with no deferred Fatalf), so the row that asked for
// the count reports it and the plan checks still run.
func rowsUnder(t testing.TB, db Beginner, tenantID string, s Statement, args []any) (int, error) {
	t.Helper()
	ctx := t.Context()
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin: %w", err)
	}
	rlstest.SetSessionTenant(t, ctx, tx, tenantID)
	var n int
	qerr := tx.QueryRow(ctx, "SELECT count(*) FROM ("+strings.TrimSuffix(strings.TrimSpace(s.SQL), ";")+") counted", args...).Scan(&n)
	if rerr := tx.Rollback(ctx); rerr != nil && qerr == nil {
		qerr = fmt.Errorf("rollback: %w", rerr)
	}
	return n, qerr
}

// checkMinRows reports a row whose statement returns fewer rows than the row asks for, or fails when run (none asked: nothing is run).
func checkMinRows(t testing.TB, db Beginner, row SortGateRow, args []any) {
	t.Helper()
	if row.MinRows == 0 {
		return
	}
	got, err := rowsUnder(t, db, row.Tenant, row.Statement, args)
	if err != nil {
		t.Errorf("SortGate %s: the statement fails when run: %v", row.Name, err)
		return
	}
	if got < row.MinRows {
		t.Errorf("SortGate %s: the statement returns %d row(s) under the seed, want at least %d (a shape that reads nothing proves nothing about its plan)", row.Name, got, row.MinRows)
	}
}

// AnalyzeUnder runs s in mode under EXPLAIN (ANALYZE) in its own rolled-back transaction of db scoped to tenantID, so the
// plan carries the rows each node really read.
func AnalyzeUnder(t testing.TB, db Beginner, tenantID string, mode PlanMode, s Statement, args []any) string {
	t.Helper()
	ctx := t.Context()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatalf("pgtest: analyze: begin: %v", err)
		return ""
	}
	rlstest.SetSessionTenant(t, ctx, tx, tenantID)
	analyze := s.Analyze
	if mode == Generic {
		analyze = s.GenericAnalyze
	}
	text, qerr := analyze(ctx, tx, args...)
	if rerr := tx.Rollback(ctx); rerr != nil {
		t.Fatalf("pgtest: analyze: rollback: %v", rerr)
	}
	if qerr != nil {
		t.Fatalf("pgtest: analyze: %v", qerr)
	}
	return text
}

// SortFindings judges an EXPLAIN (ANALYZE, FORMAT JSON) plan against a row that wants a Sort: the scans under each
// Sort read at most SortRows rows (the rows each answered plus the ones its filter and its index recheck removed, over
// all its loops), and no node is a Seq Scan. Measured rows read cover a seeking scan and a small set read whole alike;
// a scan that walks a company to find a few rows reads them all and fails. It is exported so a package's own gate can
// judge a plan it analysed itself.
func SortFindings(t testing.TB, plan string, row SortGateRow) []string {
	t.Helper()
	return sortFindings(t, plan, row)
}

func sortFindings(t testing.TB, plan string, row SortGateRow) []string {
	t.Helper()
	root := ParsePlan(t, plan)
	var out []string
	var seq []string
	root.Walk(func(n PlanNode) {
		if n.NodeType == "Seq Scan" {
			seq = append(seq, n.Relation)
		}
	})
	if len(seq) > 0 { // once, whatever the number of scans
		out = append(out, fmt.Sprintf("the plan has a Seq Scan (of %s)", strings.Join(seq, ", ")))
	}
	return append(out, readFindings(t, plan, row)...)
}

// readFindings is [SortFindings] without the Seq Scan check: the rows the scans under each Sort read against SortRows.
func readFindings(t testing.TB, plan string, row SortGateRow) []string {
	t.Helper()
	var out []string
	ParsePlan(t, plan).Walk(func(n PlanNode) {
		if n.NodeType != "Sort" && n.NodeType != "Incremental Sort" {
			return
		}
		var read float64
		for _, c := range n.Plans {
			c.Walk(func(s PlanNode) {
				if readsRows(s) {
					read += rowsRead(s)
				}
			})
		}
		bound, _ := row.sortBound()
		if bound == 0 {
			bound = row.SortRows
		}
		if read > float64(bound) {
			out = append(out, fmt.Sprintf("the scans under a Sort read %.0f rows, over its bound of %d (%s)", read, bound, row.SortBound))
		}
	})
	return out
}

// rowsRead is the most rows a scan can have read: its answered rows and the ones its filter and index recheck removed,
// over all its loops. EXPLAIN reports each per loop, rounded to a whole number, so over several loops each of the three
// may be half a row short per loop: the count adds that (an upper bound, never an under-count).
func rowsRead(s PlanNode) float64 {
	perLoop := s.ActualRows + s.RemovedByFilter + s.RemovedByRecheck
	loops := max(s.ActualLoops, 1)
	if loops > 1 {
		perLoop += 1.5
	}
	return math.Ceil(perLoop * loops)
}

// readsRows says whether a node's rows count as rows read: a scan that produces them (a table, an index, a CTE, a function, a
// worktable, a bitmap heap scan), not a Subquery Scan that passes on the rows of the plan beneath it (its leaf scans count them) and
// not a Bitmap Index Scan (the heap scan above it reports the rows).
func readsRows(n PlanNode) bool {
	return strings.HasSuffix(n.NodeType, "Scan") && n.NodeType != "Bitmap Index Scan" && n.NodeType != "Subquery Scan"
}

// ScanFindings judges an analysed plan against the row's list scan budget ([SortGateRow.ScanBudget]): every scan of the plan, under a Sort or
// not, counts the rows it read (answered, removed by filter, removed by index recheck, over its loops), and the plan may read at most the
// budget and the one look-ahead row; with ScanAtLeast it must read that many, so a seed too small to spend the budget proves nothing. The
// row's `scan_budget` argument must be the budget it states. It is exported so a package's own gate can judge a plan it analysed itself.
func ScanFindings(t testing.TB, plan string, row SortGateRow) []string {
	t.Helper()
	var out []string
	if row.ScanBudget > 0 {
		if got, ok := row.Named["scan_budget"]; !ok || fmt.Sprint(got) != fmt.Sprint(row.ScanBudget) {
			return []string{fmt.Sprintf("ScanBudget %d is not the row's scan_budget argument (%v): the bound is read from the statement's own arguments", row.ScanBudget, got)}
		}
	}
	var read float64
	ParsePlan(t, plan).Walk(func(n PlanNode) {
		if readsRows(n) {
			read += rowsRead(n)
		}
	})
	if row.ScanBudget > 0 && read > float64(row.ScanBudget+1) {
		out = append(out, fmt.Sprintf("the scans read %.0f rows, over the scan budget of %d and its look-ahead row", read, row.ScanBudget))
	}
	if row.ScanAtLeast > 0 && read < float64(row.ScanAtLeast) {
		out = append(out, fmt.Sprintf("the scans read %.0f rows, under the %d the seed must make them read (a seed too small to spend the budget proves nothing)", read, row.ScanAtLeast))
	}
	return out
}
