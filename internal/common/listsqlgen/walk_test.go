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
	w.Statements[0].Key, w.Statements[0].KeyParam = "", ""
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

// A statement orders by exactly one of a key, several keys or the id alone: two at once is a spec that does not say what it walks, and the
// generator refuses it instead of choosing (a Keys list beside a Key silently dropped the Key).
func TestWalkSet_RefusesAKeyBesideKeysOrAnIDOnlyWalk(t *testing.T) {
	t.Parallel()
	keys := []listsqlgen.WalkKey{{Name: "rank", Param: "sqlc.arg(cursor_num)::bigint"}}
	for name, mutate := range map[string]func(*listsqlgen.WalkStatement){
		"Key and Keys":                   func(s *listsqlgen.WalkStatement) { s.Keys = keys },
		"Key and IDOnly":                 func(s *listsqlgen.WalkStatement) { s.IDOnly = true },
		"Keys and IDOnly":                func(s *listsqlgen.WalkStatement) { s.Key, s.KeyParam, s.Keys, s.IDOnly = "", "", keys, true },
		"no key at all":                  func(s *listsqlgen.WalkStatement) { s.Key, s.KeyParam = "", "" },
		"a Key with no cursor parameter": func(s *listsqlgen.WalkStatement) { s.KeyParam = "" },
		"a key with no name": func(s *listsqlgen.WalkStatement) {
			s.Key, s.KeyParam = "", ""
			s.Keys = []listsqlgen.WalkKey{{Param: "p"}}
		},
	} {
		w := walkSet()
		mutate(&w.Statements[0])
		if _, err := w.Render(false); err == nil {
			t.Errorf("%s: rendered, want an error", name)
		}
		if _, err := w.RenderBatch(); err == nil {
			t.Errorf("%s: the batch rendered, want an error", name)
		}
	}
}

// The null segment of a nullable sort is ordered by the id alone.
func TestWalkSet_AnIDOnlyWalkKeysOnTheIDAlone(t *testing.T) {
	t.Parallel()
	w := walkSet()
	w.Statements[0].Key, w.Statements[0].KeyParam = "", ""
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
	st.Key, st.KeyParam = "last_contacted_at", "sqlc.arg(cursor_time)::timestamptz"
	withValue, nulls, err := listsqlgen.NullSegments(st, "last_contacted_at", "ListByCreatedNulls")
	if err != nil {
		t.Fatal(err)
	}
	if withValue.Seek != "a = sqlc.arg(a)::text AND last_contacted_at IS NOT NULL" || withValue.Key != "last_contacted_at" {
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

// The null segment of a sort over several keys keeps the keys after the nullable one: the rows with no last_contacted_at of a list ordered by
// (last_contacted_at, created_at, id) are walked by (created_at, id), not by the id alone, so the null segment's order is the sort's order on
// the rest of the key, and its cursor carries that created_at.
func TestNullSegments_ACompositeKeyKeepsTheRemainingKeys(t *testing.T) {
	t.Parallel()
	st := walkSet().Statements[0]
	st.Key, st.KeyParam = "", ""
	st.Keys = []listsqlgen.WalkKey{
		{Name: "last_contacted_at", Param: "sqlc.arg(cursor_time)::timestamptz"},
		{Name: "created_at", Param: "sqlc.arg(cursor_created)::timestamptz"},
	}
	withValue, nulls, err := listsqlgen.NullSegments(st, "last_contacted_at", "ListByNulls")
	if err != nil {
		t.Fatal(err)
	}
	if len(withValue.Keys) != 2 || nulls.IDOnly || len(nulls.Keys) != 1 || nulls.Keys[0].Name != "created_at" || nulls.Key != "" {
		t.Fatalf("value %+v, nulls %+v", withValue, nulls)
	}
	sql, err := listsqlgen.WalkSet{Table: "s.t", Columns: []string{"id", "created_at"}, Statements: []listsqlgen.WalkStatement{nulls}}.Render(false)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"SELECT sqlc.arg(cursor_created)::timestamptz AS created_at, sqlc.arg(cursor_id)::uuid AS id OFFSET 0",
		"(created_at, id) > (c.created_at, c.id)",
		"last_contacted_at IS NULL",
	} {
		if !strings.Contains(sql, want) {
			t.Errorf("the null segment lacks %q:\n%s", want, sql)
		}
	}
}

// A null segment can only split on the column the statement orders by first: any other column is a mistake in the spec, not a walk.
func TestNullSegments_RefuseAColumnThatIsNotTheFirstKey(t *testing.T) {
	t.Parallel()
	st := walkSet().Statements[0] // ordered by created_at
	if _, _, err := listsqlgen.NullSegments(st, "last_contacted_at", "ListByNulls"); err == nil {
		t.Error("split on a column the statement does not order by first")
	}
	if _, _, err := listsqlgen.NullSegments(listsqlgen.WalkStatement{Name: "x", IDOnly: true}, "id", "ListByNulls"); err == nil {
		t.Error("split an id-only walk")
	}
}

// A walk's parameters are the key parameters, the cursor's id and the ones every walk takes: the list the reader's cursor binds from.
func TestWalkStatement_CursorParamsAreTheKeysThenTheID(t *testing.T) {
	t.Parallel()
	st := walkSet().Statements[0]
	st.Key, st.KeyParam = "", ""
	st.Keys = []listsqlgen.WalkKey{{Name: "rank", Param: "sqlc.arg(cursor_num)::bigint"}, {Name: "created_at", Param: "sqlc.arg(cursor_time)::timestamptz"}}
	got := st.CursorParams()
	if len(got) != 3 || got[0] != "cursor_num" || got[1] != "cursor_time" || got[2] != "cursor_id" {
		t.Errorf("cursor params = %v", got)
	}
	if got := (listsqlgen.WalkStatement{IDOnly: true}).CursorParams(); len(got) != 1 || got[0] != "cursor_id" {
		t.Errorf("id-only cursor params = %v", got)
	}
}
