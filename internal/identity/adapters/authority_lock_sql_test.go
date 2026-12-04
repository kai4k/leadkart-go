package adapters_test

import (
	"os"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/adapters"
)

// The tenant authority lock has one key expression. cmd/bootstrap, which holds a database/sql
// transaction and cannot call the sqlc query, takes it through adapters.LockTenantAuthoritySQL;
// if the two statements drift, bootstrap would lock a different key than every authority
// command and stop serialising against them.
func TestLockTenantAuthoritySQL_MatchesTheSqlcQuery(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("sql/authority_lock.sql")
	if err != nil {
		t.Fatal(err)
	}
	var stmt []string
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "--") {
			stmt = append(stmt, strings.TrimSpace(line))
		}
	}
	query := strings.TrimSuffix(strings.TrimSpace(strings.Join(stmt, " ")), ";")
	query = strings.ReplaceAll(query, "sqlc.arg(tenant_id)", "$1")
	if query != adapters.LockTenantAuthoritySQL {
		t.Fatalf("sql/authority_lock.sql = %q, adapters.LockTenantAuthoritySQL = %q; they must be the same statement", query, adapters.LockTenantAuthoritySQL)
	}
}
