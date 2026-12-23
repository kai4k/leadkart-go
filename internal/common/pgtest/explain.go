//go:build integration

package pgtest

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

var (
	sqlcNamed      = regexp.MustCompile(`sqlc\.(n?)arg\('?(\w+)'?\)`) // sqlc takes the name bare or quoted
	sqlcPositional = regexp.MustCompile(`\$(\d+)`)
	sqlcEmbed      = regexp.MustCompile(`sqlc\.embed\((\w+)\)`) // a joined table's whole row, as sqlc expands it
)

// Statement is one sqlc query read from a module's .sql file with every sqlc.arg / sqlc.narg macro
// replaced by the numbered placeholder sqlc itself emits, so an EXPLAIN gate plans the text the
// repository ships, not a hand-copied approximation that can drift from it.
type Statement struct {
	SQL string
	// count is the highest placeholder number; positional is the highest hand-written $n (a slot the
	// repository always sends, unlike a sqlc.narg it may never leave NULL).
	count      int
	positional int
	named      map[string]namedArg
}

// namedArg is one sqlc macro's placeholder number and whether it may be NULL (sqlc.narg).
type namedArg struct {
	n        int
	nullable bool
}

// ShippedStatement reads the sqlc query called name out of file (a path relative to the test's package
// directory). Positional $n placeholders keep their number; named macros take the next numbers in order
// of first appearance, as sqlc numbers them; sqlc.embed(alias) becomes alias.*.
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

// StatementOf numbers the placeholders of a sqlc statement given as text, as [ShippedStatement] does for one read from a file (a statement a test renders).
func StatementOf(sql string) Statement { return numberPlaceholders(sql) }

func numberPlaceholders(sql string) Statement {
	sql = sqlcEmbed.ReplaceAllString(sql, "$1.*")
	st := Statement{named: map[string]namedArg{}}
	for _, m := range sqlcPositional.FindAllStringSubmatch(sql, -1) {
		n, _ := strconv.Atoi(m[1])
		st.count = max(st.count, n)
		st.positional = max(st.positional, n)
	}
	st.SQL = sqlcNamed.ReplaceAllStringFunc(sql, func(macro string) string {
		m := sqlcNamed.FindStringSubmatch(macro)
		nullable, argName := m[1] == "n", m[2]
		arg, ok := st.named[argName]
		if !ok {
			st.count++
			arg = namedArg{n: st.count, nullable: true}
		}
		// one sqlc.arg use makes the argument NOT NULL, as sqlc types it
		arg.nullable = arg.nullable && nullable
		st.named[argName] = arg
		return "$" + strconv.Itoa(arg.n)
	})
	return st
}

// Args lays the positional values ($1..) then the named ones out in placeholder order. A sqlc.narg
// that is not listed is NULL (a first-page cursor). A sqlc.arg that is not listed fails the test: the
// repository always sends it, and planning it as NULL would gate a predicate production never runs
// (a NOT NULL argument added to a statement after its gate was written).
func (s Statement) Args(t testing.TB, positional []any, named map[string]any) []any {
	t.Helper()
	// A hand-written $n is the same kind of slot as a sqlc.arg: the repository always sends it, so an
	// omitted or nil one is a mistake in the call, not a NULL the gate means to plan — the mistake is
	// silent otherwise, the statement plans as `WHERE … = NULL`, the planner folds it to false and the
	// gate judges a plan with no relation in it.
	if len(positional) != s.positional {
		t.Fatalf("pgtest: Statement.Args: the statement takes %d positional placeholder(s), got %d value(s)", s.positional, len(positional))
	}
	for i, v := range positional {
		if v == nil {
			t.Fatalf("pgtest: Statement.Args: positional $%d is nil", i+1)
		}
	}
	out := make([]any, s.count)
	copy(out, positional)
	var missing []string
	for argName, arg := range s.named {
		v, ok := named[argName]
		if !ok && !arg.nullable {
			missing = append(missing, argName)
		}
		out[arg.n-1] = v
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		t.Fatalf("pgtest: Statement.Args: no value for sqlc.arg %s (only a sqlc.narg may be left out, as NULL)", strings.Join(missing, ", "))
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

// verbosePlan is [Statement.Plan] with EXPLAIN (VERBOSE): the plan names each relation's schema, which the plan the gates match on does not
// (VERBOSE also qualifies the columns in every condition, so it never replaces that plan).
func (s Statement) verbosePlan(ctx context.Context, tx pgx.Tx, args ...any) (string, error) {
	var raw []byte
	if err := tx.QueryRow(ctx, "EXPLAIN (VERBOSE, FORMAT JSON) "+s.SQL, args...).Scan(&raw); err != nil {
		return "", fmt.Errorf("pgtest: explain verbose: %w", err)
	}
	return string(raw), nil
}

// verboseGenericPlan is [Statement.GenericPlan] with EXPLAIN (VERBOSE).
func (s Statement) verboseGenericPlan(ctx context.Context, tx pgx.Tx, args ...any) (string, error) {
	return s.genericExplain(ctx, tx, "EXPLAIN (VERBOSE, FORMAT JSON)", args)
}

// Analyze is [Statement.Plan] run for real: EXPLAIN (ANALYZE, FORMAT JSON) of the custom plan, so the plan carries the rows each
// node read. Runs inside tx, which the caller rolls back (the statement executes).
func (s Statement) Analyze(ctx context.Context, tx pgx.Tx, args ...any) (string, error) {
	var raw []byte
	if err := tx.QueryRow(ctx, "EXPLAIN (ANALYZE, FORMAT JSON) "+s.SQL, args...).Scan(&raw); err != nil {
		return "", fmt.Errorf("pgtest: explain analyze: %w", err)
	}
	return string(raw), nil
}

// GenericPlan returns the plan Postgres keeps once a prepared statement has switched to its generic
// plan (what pgx's statement cache reaches after five executions): the parameters are unknown to the
// planner, so a catch-all "$n IS NULL OR ..." predicate cannot be simplified away. Runs inside tx.
//
// A prepared statement is session state: it outlives the transaction on a pooled connection, and a
// rollback does not undo it. So the EXPLAIN runs under a savepoint: when it fails, only the savepoint
// aborts, the transaction can still DEALLOCATE, and the next plan on the connection reports its own
// verdict instead of "prepared statement already exists".
func (s Statement) GenericPlan(ctx context.Context, tx pgx.Tx, args ...any) (string, error) {
	return s.genericExplain(ctx, tx, "EXPLAIN (FORMAT JSON)", args)
}

// GenericAnalyze is [Statement.GenericPlan] run for real: EXPLAIN (ANALYZE) of the forced generic plan, so the plan carries
// the rows each node read. Runs inside tx, which the caller rolls back (the statement executes).
func (s Statement) GenericAnalyze(ctx context.Context, tx pgx.Tx, args ...any) (string, error) {
	return s.genericExplain(ctx, tx, "EXPLAIN (ANALYZE, FORMAT JSON)", args)
}

func (s Statement) genericExplain(ctx context.Context, tx pgx.Tx, explain string, args []any) (string, error) {
	if _, err := tx.Exec(ctx, "SET LOCAL plan_cache_mode = force_generic_plan"); err != nil {
		return "", fmt.Errorf("pgtest: generic plan mode: %w", err)
	}
	const prep = "pgtest_generic_plan"
	if _, err := tx.Exec(ctx, "PREPARE "+prep+" AS "+s.SQL); err != nil {
		return "", fmt.Errorf("pgtest: prepare: %w", err)
	}
	lits := make([]string, len(args))
	for i, a := range args {
		lits[i] = literal(a)
	}
	execute := explain + " EXECUTE " + prep
	if len(lits) > 0 { // EXECUTE of a statement without parameters takes no parentheses
		execute += "(" + strings.Join(lits, ", ") + ")"
	}
	raw, explainErr := explainUnderSavepoint(ctx, tx, execute)
	if _, err := tx.Exec(ctx, "DEALLOCATE "+prep); err != nil {
		return "", errors.Join(explainErr, fmt.Errorf("pgtest: deallocate: %w", err))
	}
	return raw, explainErr
}

// Beginner is a pool or a connection: what opens the transaction a plan is read in.
type Beginner interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// PlanBoth returns the statement's custom and generic plans (keys "custom" and "generic"), each read in its
// own transaction of db scoped to the company tenantID and rolled back, so a gate checks both plans a
// statement runs under with the row security production runs it under.
func (s Statement) PlanBoth(t testing.TB, db Beginner, tenantID string, args ...any) map[string]string {
	t.Helper()
	return map[string]string{
		string(Custom):  planUnder(t, db, tenantID, Custom, s, args),
		string(Generic): planUnder(t, db, tenantID, Generic, s, args),
	}
}

// explainUnderSavepoint runs one EXPLAIN under a savepoint of tx, rolled back whatever the outcome.
func explainUnderSavepoint(ctx context.Context, tx pgx.Tx, explain string) (string, error) {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("pgtest: savepoint: %w", err)
	}
	var raw []byte
	err = sp.QueryRow(ctx, explain).Scan(&raw)
	if rerr := sp.Rollback(ctx); rerr != nil {
		return "", errors.Join(err, fmt.Errorf("pgtest: rollback to savepoint: %w", rerr))
	}
	if err != nil {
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
	case pgtype.Date:
		switch {
		case !x.Valid:
			return "NULL"
		case x.InfinityModifier != pgtype.Finite:
			return "'" + x.InfinityModifier.String() + "'"
		}
		return "'" + x.Time.Format(time.DateOnly) + "'"
	case []string:
		return "'{" + strings.Join(x, ",") + "}'"
	case driver.Valuer:
		// A pgtype wrapper (pgconv's Timestamptz, UUID, Text …) renders its own value; without this the
		// default branch quotes the struct's formatting ("{2026-01-01 00:00:00 +0000 UTC finite true}"),
		// which Postgres refuses — a generic plan that fails to run, not a plan the gate judged.
		v, err := x.Value()
		if err != nil {
			return "NULL"
		}
		return literal(v)
	default:
		return "'" + strings.ReplaceAll(fmt.Sprint(x), "'", "''") + "'"
	}
}
