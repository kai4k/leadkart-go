// arch-test:raw-sql-justified — the walk template's own test: the strings are the SQL fragments the generator must render, compared as text, never run.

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
		inner := seek[strings.LastIndex(seek, "WHERE"):]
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

// A walk may order by several columns (every one in the walk's direction) and then the id: the keyset compares the whole tuple, and each column
// starts from its own cursor parameter.
func TestWalkSet_ACompositeKeyComparesTheWholeTuple(t *testing.T) {
	t.Parallel()
	w := walkSet()
	w.Statements[0].Keys = []listsqlgen.WalkKey{
		{Name: "temperature_rank", Param: "sqlc.arg(cursor_num)::bigint"},
		{Name: "created_at", Param: "sqlc.arg(cursor_time)::timestamptz"},
	}
	w.Statements[0].Desc = true
	sql, err := w.Render(false)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"SELECT sqlc.arg(cursor_num)::bigint AS temperature_rank, sqlc.arg(cursor_time)::timestamptz AS created_at, sqlc.arg(cursor_id)::uuid AS id OFFSET 0",
		"(temperature_rank, created_at, id) < (c.temperature_rank, c.created_at, c.id)",
		"(temperature_rank, created_at, id) < (w.temperature_rank, w.created_at, w.id)",
		"ORDER  BY temperature_rank DESC, created_at DESC, id DESC",
	} {
		if !strings.Contains(sql, want) {
			t.Errorf("the walk lacks %q:\n%s", want, sql)
		}
	}
}

// The null segment of a nullable sort is ordered by the id alone.
func TestWalkSet_AnIDOnlyWalkKeysOnTheIDAlone(t *testing.T) {
	t.Parallel()
	w := walkSet()
	w.Statements[0].IDOnly = true
	sql, err := w.Render(false)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"SELECT sqlc.arg(cursor_id)::uuid AS id OFFSET 0",
		"(id) > (c.id)",
		"ORDER  BY id ASC",
	} {
		if !strings.Contains(sql, want) {
			t.Errorf("the walk lacks %q:\n%s", want, sql)
		}
	}
}

// A nullable sort walks two segments: the rows with a value by the key, the rows without one by the id alone.
func TestNullSegments_SplitTheWalkIntoValueAndNullSegments(t *testing.T) {
	t.Parallel()
	st := walkSet().Statements[0]
	withValue, nulls := listsqlgen.NullSegments(st, "last_contacted_at", "ListByCreatedNulls")
	if withValue.Seek != "a = sqlc.arg(a)::text AND last_contacted_at IS NOT NULL" || withValue.Key != "created_at" {
		t.Errorf("value segment = %+v", withValue)
	}
	if nulls.Name != "ListByCreatedNulls" || !nulls.IDOnly || nulls.Seek != "a = sqlc.arg(a)::text AND last_contacted_at IS NULL" {
		t.Errorf("null segment = %+v", nulls)
	}
	nulls.Residuals = st.Residuals
	sql, err := listsqlgen.WalkSet{Table: "s.t", Columns: []string{"id", "a"}, Statements: []listsqlgen.WalkStatement{nulls}}.Render(false)
	if err != nil || !strings.Contains(sql, "ORDER  BY id ASC") {
		t.Errorf("the null segment is not ordered by id: %v\n%s", err, sql)
	}
}
