//go:build integration

// arch-test:no-timeout-needed — t.Context() against the package's own container, whose startup is bounded in RunMain.

package pgtest_test

import (
	"context"
	"crypto/md5"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// runFixture runs testdata/fixtures/<name>.sql on db: the throwaway tables and session settings the gates are
// tested against, kept as files so no test holds statement text.
func runFixture(t testing.TB, db *pgx.Conn, name string) {
	t.Helper()
	if _, err := db.Exec(t.Context(), fixtureText(t, name)); err != nil {
		t.Fatalf("fixture %s: %v", name, err)
	}
}

// fixtureText is the text of testdata/fixtures/<name>.sql.
func fixtureText(t testing.TB, name string) string {
	t.Helper()
	raw, err := os.ReadFile("testdata/fixtures/" + name + ".sql")
	if err != nil {
		t.Fatalf("fixture %s: %v", name, err)
	}
	return string(raw)
}

// runFixtureAfter runs a fixture at cleanup, past the test's canceled context.
func runFixtureAfter(t *testing.T, db *pgx.Conn, name string) {
	t.Helper()
	t.Cleanup(func() {
		raw, err := os.ReadFile("testdata/fixtures/" + name + ".sql")
		if err == nil {
			_, _ = db.Exec(context.WithoutCancel(t.Context()), string(raw))
		}
	})
}

// md5UUID is the uuid the fixtures derive from a seed text: md5(seed)::uuid.
func md5UUID(seed string) string {
	sum := md5.Sum([]byte(seed))
	id, _ := uuid.FromBytes(sum[:])
	return id.String()
}
