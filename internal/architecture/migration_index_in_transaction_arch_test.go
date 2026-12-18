package architecture_test

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The repository builds an index inside its migration's transaction, under SET LOCAL lock_timeout (ADR 0089 §6, the same
// early-phase pattern as 20260518000001 and 20260603000001): no migration is NO TRANSACTION and none creates an index
// CONCURRENTLY, so one migration cannot be the odd one out of how a deploy applies them. Moving to the concurrent form is a
// decision for every index at once (and for the hot-table gate to mark its tables), not one migration's.
var (
	noTransactionRe      = regexp.MustCompile(`(?im)^\s*--\s*\+goose\s+NO\s+TRANSACTION\b`)
	concurrentlyIndexRe  = regexp.MustCompile(`(?is)\b(?:CREATE|DROP)\s+(?:UNIQUE\s+)?INDEX\s+CONCURRENTLY\b`)
	reindexConcurrentlyR = regexp.MustCompile(`(?is)\bREINDEX\b[^;]*\bCONCURRENTLY\b`)
)

// outOfTransactionIndexWork names what in a migration's source builds an index outside its transaction.
func outOfTransactionIndexWork(src string) []string {
	var out []string
	if noTransactionRe.MatchString(src) {
		out = append(out, "-- +goose NO TRANSACTION")
	}
	code := stripSQLComments(src)
	if concurrentlyIndexRe.MatchString(code) {
		out = append(out, "CREATE/DROP INDEX CONCURRENTLY")
	}
	if reindexConcurrentlyR.MatchString(code) {
		out = append(out, "REINDEX ... CONCURRENTLY")
	}
	return out
}

func TestMigrationIndexes_BuildInTheirTransaction(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob(filepath.Join(migrationsDir(t), "*.sql"))
	if err != nil || len(files) == 0 {
		t.Fatalf("migrations: %v (%d)", err, len(files))
	}
	slices.Sort(files)
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if found := outOfTransactionIndexWork(string(src)); len(found) > 0 {
			t.Errorf("%s builds an index outside its transaction (%s): the repo's practice is in-transaction under lock_timeout", filepath.Base(f), strings.Join(found, ", "))
		}
	}
}

func TestMigrationIndexes_NamesItsPlants(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		sql  string
		want int
	}{
		"in-transaction index":      {"-- +goose Up\nSET LOCAL lock_timeout = '5s';\nCREATE INDEX i ON a.b (c);", 0},
		"a comment that says so":    {"-- not CONCURRENTLY, no NO TRANSACTION\nCREATE INDEX i ON a.b (c);", 0},
		"NO TRANSACTION":            {"-- +goose NO TRANSACTION\n-- +goose Up\nCREATE INDEX i ON a.b (c);", 1},
		"CREATE INDEX CONCURRENTLY": {"-- +goose Up\nCREATE INDEX CONCURRENTLY i ON a.b (c);", 1},
		"unique and dropped":        {"DROP INDEX CONCURRENTLY i;\nCREATE UNIQUE INDEX CONCURRENTLY j ON a.b (c);", 1},
		"reindex":                   {"REINDEX INDEX CONCURRENTLY i;", 1},
		"both forms":                {"-- +goose NO TRANSACTION\nCREATE INDEX CONCURRENTLY i ON a.b (c);", 2},
	} {
		if got := len(outOfTransactionIndexWork(tc.sql)); got != tc.want {
			t.Errorf("%s: %d findings, want %d", name, got, tc.want)
		}
	}
}
