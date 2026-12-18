package listsqlgen_test

import (
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/listsqlgen"
)

func walkSet() listsqlgen.WalkSet {
	return listsqlgen.WalkSet{
		Table: "s.t", Columns: []string{"id", "a", "created_at"},
		Statements: []listsqlgen.WalkStatement{{
			Name: "ListByCreated", Doc: "oldest first", Key: "created_at", KeyParam: "sqlc.arg(cursor_time)::timestamptz",
			Seek: "a = sqlc.arg(a)::text", Residuals: []string{"(s.a <> 'x')"},
		}},
	}
}

// A walk's residuals are evaluated on the row the LIMIT 1 seek returns, never inside it: the seek holds the index's own conditions and the
// keyset only, so one step reads one index entry.
func TestWalkSet_ResidualsAreOutsideTheSeek(t *testing.T) {
	t.Parallel()
	sql, err := walkSet().Render(false)
	if err != nil {
		t.Fatal(err)
	}
	for _, seek := range strings.Split(sql, "LIMIT  1)")[:2] {
		inner := seek[strings.LastIndex(seek, "SELECT id, a, created_at"):]
		if strings.Contains(inner, "s.a <> 'x'") {
			t.Errorf("a residual sits inside a seek:\n%s", inner)
		}
	}
	for _, want := range []string{"WITH RECURSIVE walk AS (", "sqlc.arg(scan_budget)::int + 1", "AS scanned, t.n"} {
		if !strings.Contains(sql, want) {
			t.Errorf("the walk lacks %q:\n%s", want, sql)
		}
	}
}

// The steps variant is the same walk with another last SELECT, so a test that counts the rows a walk stepped over counts the shipped walk's.
func TestWalkSet_StepsVariantSharesTheWalk(t *testing.T) {
	t.Parallel()
	prod, _ := walkSet().Render(false)
	steps, err := walkSet().Render(true)
	if err != nil {
		t.Fatal(err)
	}
	head := func(s string) string { h, _, _ := strings.Cut(s, "\n)\nSELECT"); return h }
	if head(prod) != strings.Replace(head(steps), "ListByCreatedSteps", "ListByCreated", 1) {
		t.Error("the steps variant differs from the shipped walk before its last SELECT")
	}
}
