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
