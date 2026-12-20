//go:build integration

// arch-test:raw-sql-reason — removes the rows a test seeded, taking the table and the predicate from the call site. It runs as
//   the owner with FK triggers off, which no typed query can do.

package pgtest

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ownerWorkLimit bounds one owner-side seed step or give-back (a VACUUM FULL of a seeded table).
const ownerWorkLimit = 2 * time.Minute

// Rows are rows a test seeded in Table: the ones DELETE FROM Table WHERE Where (with Args) removes.
type Rows struct {
	Table, Where string
	Args         []any
}

type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// GiveBack registers a cleanup that gives the shared container back as the test found it, as the
// schema owner: it deletes rows in the order given (children first; with session_replication_role =
// replica, so no trigger or foreign key runs), then runs VACUUM FULL ANALYZE on each table once.
//
// The VACUUM is what makes the next plan gate independent of this test: a DELETE leaves the pages,
// the B-tree height and the statistics of the seeded rows behind, and the next gate's plan is priced
// on them (a bulk seed's dead pages flipped another gate's index; a raised B-tree height flipped a
// tie between two equal keys). Plain VACUUM keeps the pages and the height; VACUUM FULL rewrites the
// table and its indexes. It takes an ACCESS EXCLUSIVE lock, so give back only from serial tests: the
// package's parallel tests run after them. Every failure fails the test.
func (c *Container) GiveBack(t testing.TB, rows ...Rows) {
	t.Helper()
	// the test begins here: the statistics [Seeded] accepts are the ones written after this point
	start, cancel := context.WithTimeout(t.Context(), ownerWorkLimit)
	defer cancel()
	if owner, err := pgx.Connect(start, c.ownerDSN); err != nil {
		t.Errorf("pgtest.GiveBack: connect as owner: %v", err)
	} else {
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

func giveBack(ctx context.Context, owner execer, rows []Rows) []error {
	var errs []error
	exec := func(sql string, args ...any) {
		if _, err := owner.Exec(ctx, sql, args...); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", sql, err))
		}
	}
	exec("SET session_replication_role = replica")
	var tables []string
	for _, r := range rows {
		stmt := "DELETE FROM " + r.Table + " WHERE " + r.Where
		// The rows are the ones the test seeded, so a DELETE that removes none matches something
		// other than what the seed wrote and leaves the bulk load for every later gate (a cleanup
		// that compared uuid text with dashes to undashed md5 did, unnoticed: re-review 5 M5).
		if tag, err := owner.Exec(ctx, stmt, r.Args...); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", stmt, err))
		} else if tag.RowsAffected() == 0 {
			errs = append(errs, fmt.Errorf("%s: removed no row: the predicate does not match what the test seeded", stmt))
		}
		if !slices.Contains(tables, r.Table) {
			tables = append(tables, r.Table)
		}
	}
	for _, table := range tables {
		exec("VACUUM FULL ANALYZE " + table)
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
