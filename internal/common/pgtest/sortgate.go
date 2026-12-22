//go:build integration

// arch-test:raw-sql-reason — counts the rows a gate's own statement returns by wrapping that statement: the statement under
//   test is the input, so it cannot itself be a generated query.

package pgtest

import (
	"context"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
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
// plan reads (or, for a want that states AltIndexes, one index of its group) and the exact number of
// Sort nodes it holds. A row with WantSorts above 0 states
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
	// AltIndexes names, for a want of WantIndexes, indexes the plan may read in that want's place: two partial indexes
	// answer the same predicate (a semi-join on one quotation probes either the pending-quotation key or the ordered
	// pending index) and the planner chooses between them by cost, so which one is not a contract. A plan reads exactly
	// one index of each want's group, and an index outside the groups still fails the row.
	AltIndexes map[string][]string
	WantSorts  int
	// SortBound says in words what the sort sees; SortRows is the number: the most rows the scans under any Sort read (rows
	// answered plus rows removed by filter or index recheck), measured by EXPLAIN (ANALYZE) on the row's seed. It is at most
	// [SortRowsCeiling] (one page and its look-ahead row). A row states one bound: SortRows or Merged; the LIMIT rule (no
	// table read under a counted Sort without a Limit) holds for both.
	SortBound string
	SortRows  int
	// Merged is the bound of a Sort that merges the page-bounded walks of several parties (a rep's customers, the suppliers a text names).
	Merged *MergedWalks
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
	// MinMatched, when above 0, is the rows flagged `matched` the statement must return under the gate's seed: a walk answers the row it stopped at
	// even when nothing matched, so MinRows is met by that row alone; MinMatched is the proof that the seed puts a match within the walk's budget.
	MinMatched int
	// ScanBudget, when above 0, is the LIST SCAN BUDGET of the row's statement: the rows it may read in all, as the server counts them in the
	// transaction that runs it once (ReadsUnder: the index entries returned and the tuples of a sequential scan, exact integers; a plan with a
	// Gather is refused). It must be the row's own `scan_budget` argument (the bound is read from the statement's arguments, never copied), and
	// the walk may read one row more (the look-ahead row that says the index goes on). A row states it with a seed where a residual filter
	// matches nothing, so the walk spends the whole budget: a walk whose index serves one filter while the rest drop rows under its LIMIT
	// reads past rows and fails here.
	ScanBudget int
	// ScanAtLeast, when above 0, is the rows the scans must read at least under ScanBudget: the proof that the seed spends the budget, not a table
	// too small to reach it.
	ScanAtLeast int
	// DeadEntries is the index entries a seed left DEAD inside the walk (MVCC bloat of rows updated while an older snapshot pins their versions,
	// that no VACUUM has cleared): the server counts them as read though the walk's step counter, which counts live entries, cannot see them.
	// A row states the exact number its seed made; the budget on live entries is judged by the statement itself (its own step count), and the
	// server's count may exceed the steps by this much and no more (see StepsColumn).
	DeadEntries int
	// DeadEntriesExact holds the server's count to exactly steps + DeadEntries instead of up to it: for a seed that pins its dead versions, so that
	// a pin which silently failed (the entries killed before the measurement) fails the row instead of passing it leniently.
	DeadEntriesExact bool
	// StepsColumn names the output column in which the statement counts its own steps (the index entries a walk says it read, live ones). When
	// set, the server's count must equal it plus the dead entries the seed left: steps <= reads <= steps + DeadEntries, so a seek that reads
	// more than one entry per step (a filter inside it) fails on every row, not only on the rows that spend the budget.
	StepsColumn string
	// StaleStatsOK, when set, is the reason this row holds its plan and its reads whatever the table's statistics say, and lifts the check that
	// they describe the table (see [StaleStatistics]): a walk that is a recursive LIMIT 1 seek of one index reads the same entries under any
	// statistics, so the row proves that on a table the seed left stale. A row that leaves it empty must plan over statistics its own test took.
	StaleStatsOK string
	// PageReads, when above 0, is the rows a walk with NO residual filter may read in all: it keeps every entry it reads, so it stops at its page
	// (the page_size argument, a page and its look-ahead row) whatever scan budget it is allowed. It must be the row's own `page_size` argument. A
	// walk that read on to the budget (a has_residual flag that did not stop it) passes ScanBudget and fails here.
	PageReads int
	// Loops, when set, holds the number of times the plan probed one index, as EXPLAIN (ANALYZE) counts the loops of its nodes: a statement that
	// probes an index once per element of an array answers few rows when most probes find nothing, so the reads cannot show how many probes it
	// made, the loops do.
	Loops *LoopBound
}

// LoopBound bounds the loops of the plan's nodes on Index (summed): at most AtMost, and exactly Exactly when that is above 0.
type LoopBound struct {
	Index           string
	AtMost, Exactly int
}

// LoopFindings says how a plan (EXPLAIN (ANALYZE) as JSON) breaks b.
func LoopFindings(t testing.TB, plan string, b LoopBound) []string {
	t.Helper()
	loops, nodes := 0.0, 0
	ParsePlan(t, plan).Walk(func(n PlanNode) {
		if n.IndexName == b.Index {
			loops += n.ActualLoops
			nodes++
		}
	})
	var out []string
	switch {
	case nodes == 0:
		out = append(out, fmt.Sprintf("no node of the plan reads %s, so its loops cannot be counted", b.Index))
	case b.AtMost > 0 && loops > float64(b.AtMost):
		out = append(out, fmt.Sprintf("%s is probed %.0f times, more than the %d the statement may make", b.Index, loops, b.AtMost))
	case b.Exactly > 0 && loops != float64(b.Exactly):
		out = append(out, fmt.Sprintf("%s is probed %.0f times, not the %d the row's seed makes it spend", b.Index, loops, b.Exactly))
	}
	return out
}

// SortRowsCeiling is the most rows the scans under a counted Sort may read: one page of a list (50) and its look-ahead row.
const SortRowsCeiling = 51

// MergedWalks bounds a Sort that merges Parties walks of the list's own index, each under a Limit of one page: it reads at most
// Parties × [SortRowsCeiling] rows. Parties is the number of parties the row's arguments name; MaxParties is the code constant that caps
// that number for the read (the gate fails a row over it), referenced from the code, never copied.
type MergedWalks struct {
	Parties, MaxParties int
	// RowLimit is the rows each party's walk and the merge are cut to (the row's own row_limit argument): 0 is [SortRowsCeiling], a page of 50 and its
	// look-ahead row; a larger page (the most is 201) states it, and the bound grows with it.
	RowLimit int
}

// sortBound is the rows the scans under a counted Sort may read, or why the row states no usable bound.
func (r SortGateRow) sortBound() (int, error) {
	stated := 0
	for _, b := range []bool{r.SortRows != 0, r.Merged != nil} {
		if b {
			stated++
		}
	}
	switch {
	case stated != 1:
		return 0, fmt.Errorf("states %d bounds (SortRows, Merged); a row states one", stated)
	case r.Merged != nil:
		m := r.Merged
		if m.Parties < 1 || m.Parties > m.MaxParties {
			return 0, fmt.Errorf("Merged.Parties %d must be between 1 and its code cap %d", m.Parties, m.MaxParties)
		}
		per := SortRowsCeiling
		if m.RowLimit > 0 {
			if got, ok := r.Named["row_limit"]; !ok || fmt.Sprint(got) != strconv.Itoa(m.RowLimit) {
				return 0, fmt.Errorf("Merged.RowLimit %d is not the row's row_limit argument (%v)", m.RowLimit, got)
			}
			per = m.RowLimit
		}
		return m.Parties * per, nil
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
	if row.StepsColumn != "" && row.ScanBudget == 0 && row.ScanAtLeast == 0 {
		t.Errorf("SortGate %s: names a StepsColumn but no ScanBudget or ScanAtLeast to judge it against", row.Name)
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
	} else if row.Merged != nil {
		t.Errorf("SortGate %s: states a Merged bound but WantSorts 0 (the bound is for a counted Sort)", row.Name)
		return
	}
	want := slices.Sorted(slices.Values(row.WantIndexes))
	for i := 1; i < len(want); i++ {
		if want[i] == want[i-1] {
			t.Errorf("SortGate %s: WantIndexes names %s twice (a plan reads each index once in this list)", row.Name, want[i])
			return
		}
	}
	for _, name := range slices.Sorted(maps.Keys(row.AltIndexes)) {
		if !slices.Contains(row.WantIndexes, name) {
			t.Errorf("SortGate %s: AltIndexes names %s, which WantIndexes does not", row.Name, name)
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
		var stale []string
		if row.StaleStatsOK == "" {
			stale = StaleStatistics(t, db, verbosePlanUnder(t, db, row.Tenant, mode, row.Statement, args))
		}
		for _, f := range stale {
			t.Errorf("SortGate %s: %s plan: %s", row.Name, mode, f)
		}
		if f := row.indexFindings(IndexNames(plan)); f != "" {
			t.Errorf("SortGate %s: %s plan %s:\n%s", row.Name, mode, f, plan)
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
		if row.ScanBudget > 0 || row.ScanAtLeast > 0 || row.PageReads > 0 {
			reading := ReadsUnder(t, db, row.Tenant, mode, row.Statement, args, row.StepsColumn)
			t.Logf("SortGate %s: read %d rows, %d steps, %d dead entries allowed", row.Name, reading.Reads, reading.Steps, row.DeadEntries)
			for _, f := range ScanReadFindings(reading, row) {
				t.Errorf("SortGate %s: %s", row.Name, f)
			}
		}
		if row.Loops != nil {
			for _, f := range LoopFindings(t, AnalyzeUnder(t, db, row.Tenant, mode, row.Statement, args), *row.Loops) {
				t.Errorf("SortGate %s: %s: %s", row.Name, mode, f)
			}
		}
		if sorts > 0 && sorts == row.WantSorts {
			for _, f := range readFindings(t, AnalyzeUnder(t, db, row.Tenant, mode, row.Statement, args), row) {
				t.Errorf("SortGate %s: %s", row.Name, f)
			}
		}
	}
}

// indexFindings reports how a plan's index reads fall short of row.WantIndexes: an index read that names no want
// and no alternative, or a want whose group (itself and its AltIndexes) the plan read other than exactly once.
func (row SortGateRow) indexFindings(got []string) string {
	known := func(name string) bool {
		if slices.Contains(row.WantIndexes, name) {
			return true
		}
		for _, alts := range row.AltIndexes {
			if slices.Contains(alts, name) {
				return true
			}
		}
		return false
	}
	var findings []string
	for _, name := range got {
		if !known(name) {
			findings = append(findings, "reads "+name+", which no want names")
		}
	}
	for _, want := range row.WantIndexes {
		group := append([]string{want}, row.AltIndexes[want]...)
		read := 0
		for _, name := range got {
			if slices.Contains(group, name) {
				read++
			}
		}
		switch {
		case read == 0:
			findings = append(findings, "reads none of ["+strings.Join(group, ", ")+"]")
		case read > 1:
			findings = append(findings, "reads "+strconv.Itoa(read)+" indexes of ["+strings.Join(group, ", ")+"]")
		}
	}
	return strings.Join(findings, "; ")
}

// planUnder plans s in mode in its own transaction of db scoped to tenantID, rolled back.
func planUnder(t testing.TB, db Beginner, tenantID string, mode PlanMode, s Statement, args []any) string {
	t.Helper()
	return planWith(t, db, tenantID, mode, args, s.Plan, s.GenericPlan)
}

// verbosePlanUnder is [planUnder] as EXPLAIN (VERBOSE): the plan that names each relation's schema.
func verbosePlanUnder(t testing.TB, db Beginner, tenantID string, mode PlanMode, s Statement, args []any) string {
	t.Helper()
	return planWith(t, db, tenantID, mode, args, s.verbosePlan, s.verboseGenericPlan)
}

func planWith(t testing.TB, db Beginner, tenantID string, mode PlanMode, args []any,
	custom, generic func(ctx context.Context, tx pgx.Tx, args ...any) (string, error)) string {
	t.Helper()
	ctx := t.Context()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatalf("pgtest: plan: begin: %v", err)
		return ""
	}
	rlstest.SetSessionTenant(t, ctx, tx, tenantID)
	plan := custom
	if mode == Generic {
		plan = generic
	}
	got, err := plan(ctx, tx, args...)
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
func rowsUnder(t testing.TB, db Beginner, tenantID string, s Statement, args []any, where string) (int, error) {
	t.Helper()
	ctx := t.Context()
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin: %w", err)
	}
	rlstest.SetSessionTenant(t, ctx, tx, tenantID)
	var n int
	qerr := tx.QueryRow(ctx, "SELECT count(*) FROM ("+strings.TrimSuffix(strings.TrimSpace(s.SQL), ";")+") counted"+where, args...).Scan(&n)
	if rerr := tx.Rollback(ctx); rerr != nil && qerr == nil {
		qerr = fmt.Errorf("rollback: %w", rerr)
	}
	return n, qerr
}

// checkMinRows reports a row whose statement returns fewer rows (or fewer rows flagged matched) than the row asks for, or fails when run (none
// asked: nothing is run).
func checkMinRows(t testing.TB, db Beginner, row SortGateRow, args []any) {
	t.Helper()
	for _, c := range []struct {
		want  int
		where string
		what  string
	}{{row.MinRows, "", "row(s)"}, {row.MinMatched, " WHERE matched", "matched row(s)"}} {
		if c.want == 0 {
			continue
		}
		got, err := rowsUnder(t, db, row.Tenant, row.Statement, args, c.where)
		if err != nil {
			t.Errorf("SortGate %s: the statement fails when run: %v", row.Name, err)
			return
		}
		if got < c.want {
			t.Errorf("SortGate %s: the statement returns %d %s under the seed, want at least %d (a shape that reads nothing proves nothing about its plan)", row.Name, got, c.what, c.want)
		}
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
