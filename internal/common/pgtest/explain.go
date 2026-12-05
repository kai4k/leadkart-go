//go:build integration

package pgtest

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

var (
	sqlcNamed      = regexp.MustCompile(`sqlc\.n?arg\('(\w+)'\)`)
	sqlcPositional = regexp.MustCompile(`\$(\d+)`)
)

// Statement is one sqlc query read from a module's .sql file with every sqlc.arg / sqlc.narg macro
// replaced by the numbered placeholder sqlc itself emits, so an EXPLAIN gate plans the text the
// repository ships, not a hand-copied approximation that can drift from it.
type Statement struct {
	SQL   string
	count int
	named map[string]int
}

// ShippedStatement reads the sqlc query called name out of file (a path relative to the test's package
// directory). Positional $n placeholders keep their number; named macros take the next numbers in order
// of first appearance, as sqlc numbers them.
func ShippedStatement(t testing.TB, file, name string) Statement {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("pgtest.ShippedStatement: %v", err)
	}
	var body []string
	found := false
	for line := range strings.SplitSeq(string(raw), "\n") {
		switch {
		case !found:
			found = strings.HasPrefix(line, "-- name: "+name+" ")
		case strings.HasPrefix(strings.TrimSpace(line), "--"):
			// a comment inside the statement
		default:
			body = append(body, line)
			if strings.HasSuffix(strings.TrimSpace(line), ";") {
				return numberPlaceholders(strings.TrimSuffix(strings.TrimSpace(strings.Join(body, "\n")), ";"))
			}
		}
	}
	t.Fatalf("pgtest.ShippedStatement: query %q not found (or unterminated) in %s", name, file)
	return Statement{}
}

func numberPlaceholders(sql string) Statement {
	st := Statement{named: map[string]int{}}
	for _, m := range sqlcPositional.FindAllStringSubmatch(sql, -1) {
		n, _ := strconv.Atoi(m[1])
		st.count = max(st.count, n)
	}
	st.SQL = sqlcNamed.ReplaceAllStringFunc(sql, func(macro string) string {
		argName := sqlcNamed.FindStringSubmatch(macro)[1]
		n, ok := st.named[argName]
		if !ok {
			st.count++
			n = st.count
			st.named[argName] = n
		}
		return "$" + strconv.Itoa(n)
	})
	return st
}

// Args lays the positional values ($1..) then the named ones out in placeholder order. A named
// argument that is not listed is NULL (a first-page cursor).
func (s Statement) Args(positional []any, named map[string]any) []any {
	out := make([]any, s.count)
	copy(out, positional)
	for argName, n := range s.named {
		out[n-1] = named[argName]
	}
	return out
}

// Plan returns the EXPLAIN (FORMAT JSON) text of the statement planned as a custom plan, the way a
// parameterised pgx query is planned on its first executions.
func (s Statement) Plan(ctx context.Context, tx pgx.Tx, args ...any) (string, error) {
	var raw []byte
	if err := tx.QueryRow(ctx, "EXPLAIN (FORMAT JSON) "+s.SQL, args...).Scan(&raw); err != nil {
		return "", fmt.Errorf("pgtest: explain: %w", err)
	}
	return string(raw), nil
}

// GenericPlan returns the plan Postgres keeps once a prepared statement has switched to its generic
// plan (what pgx's statement cache reaches after five executions): the parameters are unknown to the
// planner, so a catch-all "$n IS NULL OR ..." predicate cannot be simplified away. Runs inside tx.
func (s Statement) GenericPlan(ctx context.Context, tx pgx.Tx, args ...any) (string, error) {
	if _, err := tx.Exec(ctx, "SET LOCAL plan_cache_mode = force_generic_plan"); err != nil {
		return "", fmt.Errorf("pgtest: generic plan mode: %w", err)
	}
	const prep = "pgtest_generic_plan"
	if _, err := tx.Exec(ctx, "PREPARE "+prep+" AS "+s.SQL); err != nil {
		return "", fmt.Errorf("pgtest: prepare: %w", err)
	}
	// session-level state outlives the transaction on a pooled connection
	defer func() { _, _ = tx.Exec(ctx, "DEALLOCATE "+prep) }()
	lits := make([]string, len(args))
	for i, a := range args {
		lits[i] = literal(a)
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "EXPLAIN (FORMAT JSON) EXECUTE "+prep+"("+strings.Join(lits, ", ")+")").Scan(&raw); err != nil {
		return "", fmt.Errorf("pgtest: explain execute: %w", err)
	}
	return string(raw), nil
}

var planIndexName = regexp.MustCompile(`"Index Name": "([^"]+)"`)

// IndexNames returns the distinct indexes an EXPLAIN (FORMAT JSON) plan reads, sorted, so a gate can
// require a statement's own index EXACTLY (no other index, no sequential scan standing in beside it)
// instead of a prefix that any index of the table satisfies.
func IndexNames(plan string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, m := range planIndexName.FindAllStringSubmatch(plan, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			out = append(out, m[1])
		}
	}
	slices.Sort(out)
	return out
}

// Purge runs the DELETE statements of a gate's cleanup in order and fails on one that removed no
// row: the seed has just put rows there, so a predicate that matches nothing (the HomeFacts
// cleanup compared uuid text with dashes to undashed md5 text) leaves the bulk load behind for
// every later gate, unnoticed (re-review 5 M5). Every statement runs; the first failure is
// returned.
func Purge(ctx context.Context, owner *pgx.Conn, statements ...string) error {
	var first error
	for _, stmt := range statements {
		tag, err := owner.Exec(ctx, stmt)
		if err == nil && tag.RowsAffected() == 0 {
			err = fmt.Errorf("pgtest.Purge: no row deleted by %.80q: the cleanup does not match what the seed wrote", strings.Join(strings.Fields(stmt), " "))
		}
		if err != nil && first == nil {
			first = err
		}
	}
	return first
}

// SeqScans returns the relations an EXPLAIN (FORMAT JSON) plan reads by sequential scan, sorted.
// A gate about the tables it seeded asserts on those: a table it did not seed (an empty one that
// a sub-plan probes) is rightly scanned, and its plan is not the gate's to pin.
func SeqScans(plan string) []string {
	var doc []struct {
		Plan map[string]any `json:"Plan"`
	}
	out := []string{}
	if err := json.Unmarshal([]byte(plan), &doc); err != nil {
		return append(out, "unparseable plan: "+err.Error())
	}
	var walk func(node map[string]any)
	walk = func(node map[string]any) {
		if node["Node Type"] == "Seq Scan" {
			rel, _ := node["Relation Name"].(string)
			out = append(out, rel)
		}
		if kids, ok := node["Plans"].([]any); ok {
			for _, k := range kids {
				if m, ok := k.(map[string]any); ok {
					walk(m)
				}
			}
		}
	}
	for _, d := range doc {
		walk(d.Plan)
	}
	slices.Sort(out)
	return out
}

// IndexNamesTied is [IndexNames] with every index of a tie group reported as the group's first
// name. Two unique indexes that serve the same one-row probe (a table's primary key and a unique
// index on the same leading column) cost the same, so which one the planner picks is not a
// property of the statement: a gate names the pair, never one of them.
func IndexNamesTied(plan string, groups ...[]string) []string {
	canon := map[string]string{}
	for _, g := range groups {
		for _, name := range g {
			canon[name] = g[0]
		}
	}
	seen := map[string]bool{}
	out := []string{}
	for _, name := range IndexNames(plan) {
		if c, ok := canon[name]; ok {
			name = c
		}
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// Settle returns shared tables to a state a later plan gate can trust after a gate that
// bulk-loaded them and deleted its rows: VACUUM (ANALYZE), one statement per table (VACUUM
// cannot run in a transaction block). A DELETE alone leaves the dead rows in the heap and in
// every index and the statistics of the bulk load, so the planner of the next gate, which runs
// in whatever order shuffle picks, plans for a table that is no longer there and flips between
// equal-cost indexes (re-review 4 follow-through: TestPermissionHolders_RankedHoldersAreOneIndexedRead
// failed after TestDirectorySearch_StaysInsideTheCompany and TestHomeFacts_Statements_UseTheirOwnIndex).
// Call it last in the gate's cleanup, on the owner connection, with a context that outlives the
// test; serial gates only (REINDEX takes an exclusive lock on the table's indexes, which a
// parallel test would meet). It gives up after a minute: a transaction a failed gate leaked
// holds a lock the REINDEX would otherwise wait on until the test binary's timeout.
func Settle(ctx context.Context, owner *pgx.Conn, tables ...string) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	for _, table := range tables {
		if _, err := owner.Exec(ctx, "VACUUM (ANALYZE) "+table); err != nil {
			return fmt.Errorf("pgtest.Settle %s: %w", table, err)
		}
		// the bulk load also bloated the indexes (VACUUM only marks their pages reusable), and the
		// planner prices equal-cost indexes by size
		if _, err := owner.Exec(ctx, "REINDEX TABLE "+table); err != nil {
			return fmt.Errorf("pgtest.Settle %s: reindex: %w", table, err)
		}
	}
	return nil
}

func literal(v any) string {
	switch x := v.(type) {
	case nil:
		return "NULL"
	case int:
		return strconv.Itoa(x)
	case int32:
		return strconv.Itoa(int(x))
	case bool:
		return strconv.FormatBool(x)
	case time.Time:
		return "'" + x.UTC().Format(time.RFC3339Nano) + "'"
	case []string:
		return "'{" + strings.Join(x, ",") + "}'"
	default:
		return "'" + strings.ReplaceAll(fmt.Sprint(x), "'", "''") + "'"
	}
}
