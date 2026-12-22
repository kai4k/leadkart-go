//go:build integration

// arch-test:raw-sql-reason — removes the rows a test seeded, taking the table and the predicate from the call site. It runs as
//   the owner with FK triggers off, which no typed query can do.

package pgtest

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ownerWorkLimit bounds one owner-side seed step or give-back (a TRUNCATE and an ANALYZE of a seeded table).
const ownerWorkLimit = 2 * time.Minute

// Rows are rows a test seeded in Table: the ones DELETE FROM Table WHERE Where (with Args) removes.
type Rows struct {
	Table, Where string
	Args         []any
}

type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// GiveBack registers a cleanup that gives the shared container back as the test found it, as the
// schema owner: it deletes rows in the order given (children first; with session_replication_role =
// replica, so no trigger or foreign key runs), then takes each table's storage, TRUNCATE and ANALYZE.
//
// The storage is what makes the next plan gate independent of this test: a DELETE leaves the pages,
// the B-tree height and the statistics of the seeded rows behind, and the next gate's plan is priced
// on them (a bulk seed's dead pages flipped another gate's index; a raised B-tree height flipped a
// tie between two equal keys). It takes an ACCESS EXCLUSIVE lock, so give back only from serial tests:
// the package's parallel tests run after them, and requireSerial refuses the ones that do not. Every
// failure fails the test.
//
// It empties the same tables the moment it is called, before the test seeds them, and takes them back
// at the end. The delete alone is not enough in either direction: a page left by any test that wrote
// before this one is what the next plan is priced on, and at an estimate of a row or two the planner
// breaks the tie between two candidate indexes on those pages. A gate's expected index lost exactly so
// when the packages' tests ran beside one another and the pages of its table, with its row count
// unchanged, were 17 times their live size.
//
// TRUNCATE, not VACUUM FULL, because a rewrite cannot be relied on here: every package's databases
// share one server, any transaction open in ANY of them pins the cluster-wide oldest xmin, and a
// VACUUM FULL under such a transaction keeps every dead row's page — measured, 247 pages before and
// after (bloat_integration_test.go). The next ANALYZE then records that size as the table's, and a
// gate that ran a moment earlier is priced at several times its live rows for a reason no reader can
// see: internal/identity's ListMemberNames read identity.persons by Bitmap Heap Scan over the pages of
// a 300,000-row seed its own test had already deleted and VACUUM FULLed. TRUNCATE swaps the storage
// whatever any session holds, so the exit half empties the tables it was given, CASCADE (a table
// another table references cannot be truncated otherwise) and leaves them analysed: a table emptied
// this way is not just row-less but compact, which is what the next gate's plan needs. Only the exit
// half may TRUNCATE: the entry half runs after a test may have seeded fixtures it plans over
// (lead_owners_integration_test.go does), so it stays a rewrite.
//
// That other reading — a table far larger than its live rows, which no VACUUM FULL could shrink —
// was a transaction a released connection was left inside, and it is fixed at the release
// ([resetSession]) as well.
func (c *Container) GiveBack(t testing.TB, rows ...Rows) {
	t.Helper()
	requireSerial(t, "GiveBack")
	// the test begins here: the statistics [Seeded] accepts are the ones written after this point
	start, cancel := context.WithTimeout(t.Context(), ownerWorkLimit)
	defer cancel()
	if owner, err := pgx.Connect(start, c.ownerDSN); err != nil {
		t.Errorf("pgtest.GiveBack: connect as owner: %v", err)
	} else {
		for _, table := range tablesOf(rows) {
			if err := compact(start, owner, table); err != nil {
				t.Errorf("pgtest.GiveBack: %v", err)
			}
		}
		RecordStart(t, owner)
		_ = owner.Close(start)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), ownerWorkLimit)
		defer cancel()
		owner, err := pgx.Connect(ctx, c.ownerDSN)
		if err != nil {
			t.Errorf("pgtest.GiveBack: connect as owner: %v", err)
			return
		}
		defer func() { _ = owner.Close(ctx) }()
		for _, err := range giveBack(ctx, owner, rows) {
			t.Errorf("pgtest.GiveBack: %v", err)
		}
	})
}

// tablesOf is the distinct tables of rows, in the order they are given (children first).
func tablesOf(rows []Rows) []string {
	tables := make([]string, 0, len(rows))
	for _, r := range rows {
		if !slices.Contains(tables, r.Table) {
			tables = append(tables, r.Table)
		}
	}
	return tables
}

// isEmpty is whether table holds no row at all, the one case a give-back's DELETE may remove none.
func isEmpty(ctx context.Context, owner execer, table string) (bool, error) {
	var held bool
	if err := owner.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM "+table+")").Scan(&held); err != nil {
		return false, err
	}
	return !held, nil
}

// compact rewrites table and every index of it, so its pages hold its live rows and nothing a test
// that went before left behind, and gathers the statistics it rewrote. It takes an ACCESS EXCLUSIVE
// lock: only a serial caller.
func compact(ctx context.Context, owner execer, table string) error {
	if _, err := owner.Exec(ctx, "VACUUM FULL ANALYZE "+table); err != nil {
		return fmt.Errorf("VACUUM FULL ANALYZE %s: %w", table, err)
	}
	return nil
}

func giveBack(ctx context.Context, owner execer, rows []Rows) []error {
	var errs []error
	exec := func(sql string, args ...any) {
		if _, err := owner.Exec(ctx, sql, args...); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", sql, err))
		}
	}
	exec("SET session_replication_role = replica")
	for _, r := range rows {
		stmt := "DELETE FROM " + r.Table + " WHERE " + r.Where
		// The rows are the ones the test seeded, so a DELETE that removes none matches something
		// other than what the seed wrote and leaves the bulk load for every later gate (a cleanup
		// that compared uuid text with dashes to undashed md5 did, unnoticed: re-review 5 M5) —
		// unless the table is empty already, which a give-back this test registered later emptied
		// (a gate that gives back in a loop registers one per round; their cleanups run last first).
		if tag, err := owner.Exec(ctx, stmt, r.Args...); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", stmt, err))
		} else if tag.RowsAffected() == 0 {
			if empty, err := isEmpty(ctx, owner, r.Table); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", stmt, err))
			} else if !empty {
				errs = append(errs, fmt.Errorf("%s: removed no row: the predicate does not match what the test seeded", stmt))
			}
		}
	}
	// TRUNCATE, never VACUUM FULL: see the doc — a transaction open in any package's database pins the
	// cluster-wide oldest xmin and a rewrite then keeps every dead row's page. One statement for every
	// table of the give-back, CASCADE because a table another table references can be truncated in no
	// other way (session_replication_role does not lift that check, only the row triggers).
	if tables := tablesOf(rows); len(tables) > 0 {
		if _, err := owner.Exec(ctx, "TRUNCATE "+strings.Join(tables, ", ")+" CASCADE"); err != nil {
			errs = append(errs, fmt.Errorf("TRUNCATE %s: %w", strings.Join(tables, ", "), err))
		} else {
			for _, table := range tables {
				// the emptied table's statistics, so a later gate that reads it without seeding or
				// analysing it finds them describing this table (zero rows), not the rows removed here
				if _, err := owner.Exec(ctx, "ANALYZE "+table); err != nil {
					errs = append(errs, fmt.Errorf("ANALYZE %s: %w", table, err))
				}
			}
		}
	}
	return errs
}

// Analyze gathers the planner statistics of tables as the schema owner. The application role does not
// own the tables, and PostgreSQL skips its ANALYZE with only a warning: a gate that analyses through
// the application pool plans on whatever statistics an earlier test left.
// It records each table as this test's own seed ([Analyze]), the only statistics a gate trusts.
func (c *Container) Analyze(t testing.TB, tables ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), ownerWorkLimit)
	defer cancel()
	owner, err := pgx.Connect(ctx, c.ownerDSN)
	if err != nil {
		t.Fatalf("pgtest.Analyze: connect as owner: %v", err)
		return
	}
	defer func() { _ = owner.Close(ctx) }()
	Analyze(t, owner, tables...) // recorded as the test's own seed: the gates trust only those tables
}
