//go:build integration

// arch-test:no-timeout-needed — shared pgtest container + pgxpool conn timeouts bound execution.

package adapters_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	ownerseed "github.com/leadkart/leadkart-go/internal/common/pgtest/ownerseed/db"
)

// ownerConn is a connection as the schema owner, closed with the test.
func ownerConn(t *testing.T) *pgx.Conn {
	t.Helper()
	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN(t))
	if err != nil {
		t.Fatalf("connect as owner: %v", err)
	}
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(t.Context())) })
	return owner
}

// seedBulkLeads copies the one real contact and lead n times as the schema owner (ownerseed.SeedBulkContacts / SeedBulkLeads): a
// tenth of the leads unlisted, three tenths sold out, the rest with slots, and every browse filter's column spread, so the planner
// sees the statistics a real table gives it.
func seedBulkLeads(t *testing.T, owner *pgx.Conn, n int32) {
	t.Helper()
	q := ownerseed.New(owner)
	if err := q.SeedBulkContacts(t.Context(), n); err != nil {
		t.Fatalf("seed bulk contacts: %v", err)
	}
	if err := q.SeedBulkLeads(t.Context(), n); err != nil {
		t.Fatalf("seed bulk leads: %v", err)
	}
}

// execAll runs each statement as the owner, passing arg to the ones that use $1.
func execAll(t *testing.T, owner *pgx.Conn, arg string, stmts ...string) {
	t.Helper()
	for _, stmt := range stmts {
		var args []any
		if arg != "" && containsDollarOne(stmt) {
			args = append(args, arg)
		}
		if _, err := owner.Exec(t.Context(), stmt, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, stmt)
		}
	}
}

func containsDollarOne(s string) bool {
	for i := 0; i+1 < len(s); i++ {
		if s[i] == '$' && s[i+1] == '1' {
			return true
		}
	}
	return false
}
