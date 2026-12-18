//go:build integration

package pgtest

import (
	"fmt"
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
// SortBound, the rows the sort can see ("one page per member"); there is no boolean bypass.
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
	// [SortRowsCeiling] (one page and its look-ahead row).
	SortBound string
	SortRows  int
}

// SortRowsCeiling is the most rows the scans under a counted Sort may read: one page of a list (50) and its look-ahead row.
const SortRowsCeiling = 51

// SortGate runs a list's plan gates from one table: per row and mode it plans the statement under
// the row's company (each in its own rolled-back transaction, as [Statement.PlanBoth] does) and
// requires exactly the row's indexes, no Seq Scan, and exactly WantSorts Sort nodes (Sort and
// Incremental Sort alike).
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
	if row.WantSorts > 0 && (row.SortRows <= 0 || row.SortRows > SortRowsCeiling) {
		t.Errorf("SortGate %s: SortRows %d must be between 1 and %d (a page and its look-ahead row)", row.Name, row.SortRows, SortRowsCeiling)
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
	for _, mode := range row.Modes {
		if mode != Custom && mode != Generic {
			t.Errorf("SortGate %s: unknown plan mode %q", row.Name, mode)
			continue
		}
		plan := planUnder(t, db, row.Tenant, mode, row.Statement, args)
		if got := IndexNames(plan); !slices.Equal(got, want) {
			t.Errorf("SortGate %s: %s plan reads %v, want %v:\n%s", row.Name, mode, got, want, plan)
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
		if sorts > 0 && sorts == row.WantSorts {
			for _, f := range readFindings(t, analyzeUnder(t, db, row.Tenant, mode, row.Statement, args), row) {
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

// analyzeUnder runs s in mode under EXPLAIN (ANALYZE) in its own rolled-back transaction of db scoped to tenantID, so the
// plan carries the rows each node really read.
func analyzeUnder(t testing.TB, db Beginner, tenantID string, mode PlanMode, s Statement, args []any) string {
	t.Helper()
	ctx := t.Context()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatalf("pgtest: analyze: begin: %v", err)
		return ""
	}
	rlstest.SetSessionTenant(t, ctx, tx, tenantID)
	var raw []byte
	var qerr error
	if mode == Generic {
		var text string
		text, qerr = s.GenericAnalyze(ctx, tx, args...)
		raw = []byte(text)
	} else {
		qerr = tx.QueryRow(ctx, "EXPLAIN (ANALYZE, FORMAT JSON) "+s.SQL, args...).Scan(&raw)
	}
	if rerr := tx.Rollback(ctx); rerr != nil {
		t.Fatalf("pgtest: analyze: rollback: %v", rerr)
	}
	if qerr != nil {
		t.Fatalf("pgtest: analyze: %v", qerr)
	}
	return string(raw)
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
				if strings.HasSuffix(s.NodeType, "Scan") && s.NodeType != "Bitmap Index Scan" { // the heap scan above it reports the rows
					read += rowsRead(s)
				}
			})
		}
		if read > float64(row.SortRows) {
			out = append(out, fmt.Sprintf("the scans under a Sort read %.0f rows, over its bound of %d (%s)", read, row.SortRows, row.SortBound))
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
