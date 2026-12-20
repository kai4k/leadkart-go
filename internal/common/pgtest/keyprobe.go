//go:build integration

// arch-test:raw-sql-reason — reads pg_catalog to answer which unique key an index covers: catalog introspection, which no
//   generated query can express.

package pgtest

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// PlanNode is the part of an EXPLAIN (FORMAT JSON) node a plan gate reads.
type PlanNode struct {
	NodeType  string `json:"Node Type"`     //nolint:tagliatelle // EXPLAIN (FORMAT JSON) names its keys
	Relation  string `json:"Relation Name"` //nolint:tagliatelle // EXPLAIN (FORMAT JSON) names its keys
	IndexName string `json:"Index Name"`    //nolint:tagliatelle // EXPLAIN (FORMAT JSON) names its keys
	// Schema is the relation's schema; EXPLAIN names it only with VERBOSE (see the plan the stale-statistics check reads).
	Schema    string `json:"Schema"`     //nolint:tagliatelle // EXPLAIN (FORMAT JSON) names its keys
	IndexCond string `json:"Index Cond"` //nolint:tagliatelle // EXPLAIN (FORMAT JSON) names its keys
	// PlanRows is the planner's estimate of the rows the node answers.
	PlanRows float64 `json:"Plan Rows"` //nolint:tagliatelle // EXPLAIN (FORMAT JSON) names its keys
	// ActualRows and ActualLoops are what EXPLAIN (ANALYZE) measured: the rows the node answered per loop, and its loops.
	ActualRows  float64 `json:"Actual Rows"`  //nolint:tagliatelle // EXPLAIN (FORMAT JSON) names its keys
	ActualLoops float64 `json:"Actual Loops"` //nolint:tagliatelle // EXPLAIN (FORMAT JSON) names its keys
	// RemovedByFilter and RemovedByRecheck are the rows a scan read and dropped (per loop).
	RemovedByFilter  float64 `json:"Rows Removed by Filter"`        //nolint:tagliatelle // EXPLAIN (FORMAT JSON) names its keys
	RemovedByRecheck float64 `json:"Rows Removed by Index Recheck"` //nolint:tagliatelle // EXPLAIN (FORMAT JSON) names its keys
	// Filter is a condition checked on each row the node read, after the index bounded the read.
	Filter string `json:"Filter"` //nolint:tagliatelle // EXPLAIN (FORMAT JSON) names its keys
	// OneTimeFilter is a Result node's constant condition ("false": the branch reads nothing).
	OneTimeFilter string `json:"One-Time Filter"` //nolint:tagliatelle // EXPLAIN (FORMAT JSON) names its keys
	// Parent is how the node feeds its parent ("Outer", "Inner", "InitPlan" for a CTE's plan, ...).
	Parent string `json:"Parent Relationship"` //nolint:tagliatelle // EXPLAIN (FORMAT JSON) names its keys
	// SubplanName names a CTE's plan ("CTE walk"), and CTEName the CTE a CTE Scan reads.
	SubplanName string     `json:"Subplan Name"` //nolint:tagliatelle // EXPLAIN (FORMAT JSON) names its keys
	CTEName     string     `json:"CTE Name"`     //nolint:tagliatelle // EXPLAIN (FORMAT JSON) names its keys
	Plans       []PlanNode `json:"Plans"`        //nolint:tagliatelle // EXPLAIN (FORMAT JSON) names its keys
}

// Walk visits n and every node beneath it, depth first.
func (n PlanNode) Walk(visit func(PlanNode)) {
	visit(n)
	for _, c := range n.Plans {
		c.Walk(visit)
	}
}

// ParsePlan returns the root node of an EXPLAIN (FORMAT JSON) plan.
func ParsePlan(t testing.TB, plan string) PlanNode {
	t.Helper()
	var plans []struct {
		Plan PlanNode `json:"Plan"` //nolint:tagliatelle // EXPLAIN (FORMAT JSON) names its keys
	}
	if err := json.Unmarshal([]byte(plan), &plans); err != nil || len(plans) == 0 {
		t.Fatalf("pgtest.ParsePlan: not an EXPLAIN (FORMAT JSON) plan (%v):\n%s", err, plan)
		return PlanNode{}
	}
	return plans[0].Plan
}

// Querier is a pool, a connection or a transaction.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// UniqueKeys are the unique indexes of Table that contain Column, each with its key columns in order:
// the indexes a probe that fixes Column may equally well use (APR-M7). The planner breaks the tie
// between them on B-tree height, which depends on the rows earlier tests left, so a gate requires the
// property (a unique-key probe), never one of their names.
type UniqueKeys struct {
	Table, Column string
	Indexes       map[string][]string
}

// UniqueKeysWith reads from the catalogue the valid, non-partial, plain-column unique indexes of table
// (schema-qualified) that contain column. A partial unique index is not a key of the whole table, so it
// never counts.
func UniqueKeysWith(t testing.TB, q Querier, table, column string) UniqueKeys {
	t.Helper()
	rows, err := q.Query(t.Context(), `
		SELECT c.relname, array_agg(a.attname::text ORDER BY k.ord)
		FROM   pg_index i
		JOIN   pg_class c ON c.oid = i.indexrelid
		CROSS  JOIN LATERAL unnest(i.indkey::int2[]) WITH ORDINALITY AS k(attnum, ord)
		JOIN   pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = k.attnum
		WHERE  i.indrelid = $1::regclass AND i.indisunique AND i.indisvalid
		  AND  i.indpred IS NULL AND i.indexprs IS NULL AND k.ord <= i.indnkeyatts
		GROUP  BY c.relname`, table)
	if err != nil {
		t.Fatalf("pgtest.UniqueKeysWith(%s): %v", table, err)
		return UniqueKeys{}
	}
	keys := UniqueKeys{Table: table, Column: column, Indexes: map[string][]string{}}
	for rows.Next() {
		var name string
		var cols []string
		if err := rows.Scan(&name, &cols); err != nil {
			t.Fatalf("pgtest.UniqueKeysWith(%s): %v", table, err)
			return UniqueKeys{}
		}
		if slices.Contains(cols, column) {
			keys.Indexes[name] = cols
		}
	}
	if err := rows.Err(); err != nil || len(keys.Indexes) == 0 {
		t.Fatalf("pgtest.UniqueKeysWith(%s): no unique key contains %s (%v)", table, column, err)
	}
	return keys
}

// RequireProbes requires every read of the table in an EXPLAIN (FORMAT JSON) plan to be a unique-key
// probe: an Index Scan of one of the keys whose condition fixes, by a scalar equality, the column and
// every key column before it, or an Index Only Scan of one whose condition fixes every key column, or every column of
// another of the keys (the primary key inside a wider key), by a scalar equality (it reads at most the one row the
// probe reads: the same probe), and at least one such read. A Seq Scan, a bitmap scan, a non-unique index, a key
// walked without its column fixed, a key column compared with an array (`= ANY (...)`: a multi-key read, one row per
// element), or an Index Only Scan of a range or with a key column open all fail.
//
// An UPDATE or DELETE plan names its table on the ModifyTable node, which writes the rows its child scans
// read: it is never a read, so it is not judged; the scans under it are.
func (k UniqueKeys) RequireProbes(t testing.TB, plan, what string) {
	t.Helper()
	k.requireProbes(t, plan, what, true)
}

// RequireKeyReadsToProbe requires every read of the table through one of the keys to be a unique-key
// probe (as RequireProbes), and at least one such read, for a statement that also reads the table some
// other way, which its gate pins itself (by index name, through [IndexNames]).
func (k UniqueKeys) RequireKeyReadsToProbe(t testing.TB, plan, what string) {
	t.Helper()
	k.requireProbes(t, plan, what, false)
}

func (k UniqueKeys) requireProbes(t testing.TB, plan, what string, everyRead bool) {
	t.Helper()
	relation := k.Table[strings.LastIndex(k.Table, ".")+1:]
	reads := 0
	ParsePlan(t, plan).Walk(func(n PlanNode) {
		if n.NodeType == "ModifyTable" {
			return // the write: its rows are judged where they are read
		}
		// an index name belongs to one table: a node that names a key reads the table through it (a
		// Bitmap Index Scan names its index but not its table)
		cols, throughKey := k.Indexes[n.IndexName]
		if !throughKey && (!everyRead || n.Relation != relation) {
			return
		}
		reads++
		fixed := cols[:slices.Index(cols, k.Column)+1] // an Index Scan: the column and every key column before it
		switch {
		case throughKey && n.NodeType == "Index Scan":
		case throughKey && n.NodeType == "Index Only Scan":
			// the same probe only when every key column is fixed, or every column of another unique key of the table
			// (the primary key inside a wider key): at most the one row
			fixed = k.narrowestKeyFixedBy(n.IndexCond, cols)
		default:
			t.Errorf("%s reads %s by %s %q, not a probe of a unique key on %s %v:\n%s", what, relation, n.NodeType, n.IndexName, k.Column, k.Indexes, plan)
			return
		}
		for _, col := range fixed {
			if !fixesByEquality(n.IndexCond, col) {
				t.Errorf("%s probes %s through %s without fixing %s (Index Cond %q):\n%s", what, relation, n.IndexName, col, n.IndexCond, plan)
			}
		}
	})
	if reads == 0 {
		t.Errorf("%s never reads %s:\n%s", what, relation, plan)
	}
}

// narrowestKeyFixedBy is the columns of a unique key of the table that cond fixes whole, each by a scalar equality,
// the fewest first; walked (the key read) when cond fixes none whole, so the caller names what it left open.
func (k UniqueKeys) narrowestKeyFixedBy(cond string, walked []string) []string {
	best := walked
	for _, key := range k.Indexes {
		if len(key) < len(best) && !slices.ContainsFunc(key, func(col string) bool { return !fixesByEquality(cond, col) }) {
			best = key
		}
	}
	return best
}

// fixesByEquality reports whether an Index Cond fixes col by a scalar equality (`col = $1`, `col = m.id`): the one
// value a probe reads. `col = ANY (...)` and `col = ALL (...)` compare col with an array, one key per element (a
// multi-key read), so they fix nothing; nor does a range. Only the bare column counts: EXPLAIN (FORMAT JSON), not
// VERBOSE, prints the scanned relation's columns bare and another relation's qualified (`m.id`), so a qualified
// `x.col = ...` in the same Index Cond is some other relation's column, whatever its name.
func fixesByEquality(cond, col string) bool {
	for _, m := range regexp.MustCompile(`(?:^|[^.\w])`+regexp.QuoteMeta(col)+` = ((?:ANY|ALL) ?\()?`).FindAllStringSubmatch(cond, -1) {
		if m[1] == "" {
			return true
		}
	}
	return false
}
