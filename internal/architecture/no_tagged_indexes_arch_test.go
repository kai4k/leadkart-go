package architecture_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// taggedIndexRe is a CREATE INDEX whose predicate says `status IS NOT NULL`: a column that is never NULL, so the predicate
// holds for every row and only steers the planner (a statement that repeats it is planned onto the index).
var taggedIndexRe = regexp.MustCompile(`(?is)CREATE\s+(?:UNIQUE\s+)?INDEX[^;]*?\bWHERE\b[^;]*\bstatus\s+IS\s+NOT\s+NULL`)

// AC3b fix wave 2 (F3): no index is tagged. A statement is held to its index by its own shape (its key order, its bound),
// and its gate names the index it reads; an always-true predicate in an index, repeated in one statement, is a hint the
// planner may stop honouring and a trap for the next statement.
// arch-test:no-negative-fixture (the plants are in TestNoTaggedIndexes_NamesItsPlants, which runs this same expression)
func TestArch_NoTaggedIndexes(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob(filepath.Join(migrationsDir(t), "*.sql"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		up, _, _ := strings.Cut(string(src), "-- +goose Down")
		if m := taggedIndexRe.FindString(up); m != "" {
			t.Errorf("%s creates an index tagged `status IS NOT NULL`: %q", filepath.Base(f), strings.Join(strings.Fields(m), " "))
		}
	}
}

// The plants of TestArch_NoTaggedIndexes: the shapes the scan refuses and those it lets be.
func TestNoTaggedIndexes_NamesItsPlants(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		sql    string
		tagged bool
	}{
		"the whole-table tag":        {"CREATE INDEX i ON t (a, b) WHERE status IS NOT NULL;", true},
		"the tag after a predicate":  {"CREATE INDEX i ON t (a, b)\n    WHERE order_id IS NOT NULL AND status IS NOT NULL;", true},
		"a unique index":             {"create unique index i on t (a) where status is not null;", true},
		"a real predicate":           {"CREATE INDEX i ON t (a, b) WHERE order_id IS NOT NULL;", false},
		"a status list":              {"CREATE INDEX i ON t (a, b) WHERE status IN ('cancelled', 'pending');", false},
		"a tag in a statement after": {"CREATE INDEX i ON t (a, b);\nSELECT 1 WHERE status IS NOT NULL;", false},
	} {
		if got := taggedIndexRe.MatchString(tc.sql); got != tc.tagged {
			t.Errorf("%s: tagged = %v, want %v", name, got, tc.tagged)
		}
	}
}
