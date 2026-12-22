//go:build integration

package pgtest

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// ownerWorkLimit bounds one owner-side step of a test.
const ownerWorkLimit = 2 * time.Minute

// Analyze gathers the planner statistics of tables as the schema owner. The application role does not
// own the tables, and PostgreSQL skips its ANALYZE with only a warning: a gate that analyses through
// the application pool plans on whatever statistics an earlier test left.
// It records each table as this test's own seed ([Analyze]), the only statistics a gate trusts.
func (c *Container) Analyze(t testing.TB, tables ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), ownerWorkLimit)
	defer cancel()
	owner, err := pgx.Connect(ctx, c.OwnerDSN(t))
	if err != nil {
		t.Fatalf("pgtest.Analyze: connect as owner: %v", err)
		return
	}
	defer func() { _ = owner.Close(ctx) }()
	Analyze(t, owner, tables...) // recorded as the test's own seed: the gates trust only those tables
}
