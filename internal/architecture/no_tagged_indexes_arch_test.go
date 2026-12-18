package architecture_test

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// AC3b fix waves 2 and 3 (F3, N7): no index is tagged. A tag is a partial-index predicate that holds for every row: `col IS NOT NULL` on a column
// the schema declares NOT NULL (a primary key counts), however it is combined (`status IS NOT NULL`, `tenant_id IS NOT NULL AND ...`). A
// statement is held to its index by its own shape (its key order, its bound), and its gate names the index it reads; an always-true predicate
// in an index, repeated in one statement, is a hint the planner may stop honouring and a trap for the next statement. What stays is a partial
// index whose predicate selects rows: a nullable column's IS [NOT] NULL (a sort's null segment, a rare link), a state list, a flag.
//
// What the rule does not see (M9): another predicate that holds for every row without saying `IS NOT NULL` over a NOT NULL column: `x >= 0` under a
// CHECK (x >= 0), `status IN (every value of the enum)`, `IS NOT NULL` on a generated column that is never null (`number_key`, which the migrations
// do not declare NOT NULL). A reviewer reads those; the gate holds the tag that was found twice.
//
// The schema is read from the migrations' Up halves in order: CREATE TABLE columns, ADD COLUMN, SET / DROP NOT NULL, DROP COLUMN.
var (
	createTableRe = regexp.MustCompile(`(?is)CREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?([\w.]+)\s*\(`)
	alterTableRe  = regexp.MustCompile(`(?is)ALTER\s+TABLE\s+(?:IF\s+EXISTS\s+)?(?:ONLY\s+)?([\w.]+)\s+([^;]*);`)
	addColumnRe   = regexp.MustCompile(`(?is)ADD\s+COLUMN\s+(?:IF\s+NOT\s+EXISTS\s+)?(\w+)\s+([^,]*?)(?:,\s*(?:ADD|ALTER|DROP)\b|$)`)
	setNotNullRe  = regexp.MustCompile(`(?is)ALTER\s+COLUMN\s+(\w+)\s+(SET|DROP)\s+NOT\s+NULL`)
	dropColumnRe  = regexp.MustCompile(`(?is)DROP\s+COLUMN\s+(?:IF\s+EXISTS\s+)?(\w+)`)
	createIndexRe = regexp.MustCompile(`(?is)CREATE\s+(?:UNIQUE\s+)?INDEX\s+(?:CONCURRENTLY\s+)?(?:IF\s+NOT\s+EXISTS\s+)?(\w+)\s+ON\s+([\w.]+)[^;]*?\bWHERE\b([^;]*);`)
	isNotNullRe   = regexp.MustCompile(`(?i)\b(\w+)\s+IS\s+NOT\s+NULL\b`)
	notNullRe     = regexp.MustCompile(`(?i)\bNOT\s+NULL\b|\bPRIMARY\s+KEY\b`)
)

// splitTop splits s at the commas outside parentheses.
func splitTop(s string) []string {
	var out []string
	depth, from := 0, 0
	for i, r := range s {
		switch r {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				out = append(out, s[from:i])
				from = i + 1
			}
		}
	}
	return append(out, s[from:])
}

// matchingParen is the index of the ')' closing the '(' at open.
func matchingParen(s string, open int) int {
	depth := 0
	for i := open; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

var constraintWords = []string{"PRIMARY", "FOREIGN", "UNIQUE", "CHECK", "CONSTRAINT", "EXCLUDE", "LIKE"}

// taggedIndexes are the indexes the migrations' Up halves (in order) create with a predicate `col IS NOT NULL` over a NOT NULL column, as
// "index on table: predicate".
func taggedIndexes(ups []string) []string {
	notNull := map[string]map[string]bool{} // table -> column -> NOT NULL
	var tagged []string
	for _, up := range ups {
		up = regexp.MustCompile(`(?m)--.*$`).ReplaceAllString(up, "")
		for _, m := range createTableRe.FindAllStringSubmatchIndex(up, -1) {
			table := strings.ToLower(up[m[2]:m[3]])
			end := matchingParen(up, m[1]-1)
			if end < 0 {
				continue
			}
			cols := map[string]bool{}
			for _, part := range splitTop(up[m[1]:end]) {
				fields := strings.Fields(part)
				if len(fields) == 0 || slices.Contains(constraintWords, strings.ToUpper(fields[0])) {
					continue
				}
				cols[strings.ToLower(fields[0])] = notNullRe.MatchString(part)
			}
			notNull[table] = cols
		}
		for _, m := range alterTableRe.FindAllStringSubmatch(up, -1) {
			table, body := strings.ToLower(m[1]), m[2]
			if notNull[table] == nil {
				notNull[table] = map[string]bool{}
			}
			for _, a := range addColumnRe.FindAllStringSubmatch(body, -1) {
				notNull[table][strings.ToLower(a[1])] = notNullRe.MatchString(a[2])
			}
			for _, a := range setNotNullRe.FindAllStringSubmatch(body, -1) {
				notNull[table][strings.ToLower(a[1])] = strings.EqualFold(a[2], "SET")
			}
			for _, a := range dropColumnRe.FindAllStringSubmatch(body, -1) {
				delete(notNull[table], strings.ToLower(a[1]))
			}
		}
		for _, m := range createIndexRe.FindAllStringSubmatch(up, -1) {
			name, table, pred := m[1], strings.ToLower(m[2]), m[3]
			for _, c := range isNotNullRe.FindAllStringSubmatch(pred, -1) {
				if notNull[table][strings.ToLower(c[1])] {
					tagged = append(tagged, name+" on "+table+": "+strings.Join(strings.Fields(pred), " "))
					break
				}
			}
		}
	}
	return tagged
}

// arch-test:no-negative-fixture (the plants are in TestNoTaggedIndexes_NamesItsPlants, which runs this same scan over a declared schema)
func TestArch_NoTaggedIndexes(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob(filepath.Join(migrationsDir(t), "*.sql"))
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(files)
	var ups []string
	var names []string
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		up, _, _ := strings.Cut(string(src), "-- +goose Down")
		ups = append(ups, up)
		names = append(names, filepath.Base(f))
	}
	// the schema is read from the real migrations: a tag on one of the lead table's NOT NULL columns would be found
	if len(taggedIndexes(append(slices.Clone(ups), "CREATE INDEX probe ON crm.crm_leads (tenant_id) WHERE tenant_id IS NOT NULL;"))) == 0 {
		t.Fatal("the migrations' schema was not read: crm.crm_leads.tenant_id is NOT NULL")
	}
	for i := range ups {
		for _, bad := range taggedIndexes(ups[:i+1]) {
			// only the indexes this migration creates: earlier ones were reported at their own step
			if i == 0 || !slices.Contains(taggedIndexes(ups[:i]), bad) {
				t.Errorf("%s creates a tagged index (a predicate that holds for every row): %s", names[i], bad)
			}
		}
	}
}

// The plants of TestArch_NoTaggedIndexes: the shapes the scan refuses and those it lets be, over a schema declared in the same text.
func TestNoTaggedIndexes_NamesItsPlants(t *testing.T) {
	t.Parallel()
	schema := `CREATE TABLE s.t (
    id uuid PRIMARY KEY,
    tenant_id uuid NOT NULL,
    status text NOT NULL DEFAULT 'a',
    note text,
    CONSTRAINT c CHECK (status <> ''),
    UNIQUE (tenant_id, note)
);
ALTER TABLE s.t ADD COLUMN later text NOT NULL DEFAULT '', ADD COLUMN opt text;
`
	for name, tc := range map[string]struct {
		sql    string
		tagged bool
	}{
		"the status tag":                       {"CREATE INDEX i ON s.t (a, b) WHERE status IS NOT NULL;", true},
		"a NOT NULL column that is not status": {"CREATE INDEX i ON s.t (a, b) WHERE tenant_id IS NOT NULL;", true},
		"a primary key column":                 {"CREATE INDEX i ON s.t (a) WHERE id IS NOT NULL;", true},
		"a column added NOT NULL":              {"CREATE INDEX i ON s.t (a) WHERE later IS NOT NULL;", true},
		"the tag beside a real predicate":      {"CREATE INDEX i ON s.t (a) WHERE note IS NOT NULL AND status IS NOT NULL;", true},
		"a unique index":                       {"create unique index i on s.t (a) where tenant_id is not null;", true},
		"a nullable column":                    {"CREATE INDEX i ON s.t (a) WHERE note IS NOT NULL;", false},
		"a column added nullable":              {"CREATE INDEX i ON s.t (a) WHERE opt IS NOT NULL;", false},
		"the null segment":                     {"CREATE INDEX i ON s.t (a) WHERE note IS NULL;", false},
		"a status list":                        {"CREATE INDEX i ON s.t (a, b) WHERE status IN ('cancelled', 'pending');", false},
		"a flag":                               {"CREATE INDEX i ON s.t (a) WHERE NOT is_deleted;", false},
		"a column of another table":            {"CREATE INDEX i ON s.other (a) WHERE tenant_id IS NOT NULL;", false},
		"a tag in a statement after":           {"CREATE INDEX i ON s.t (a, b);\nSELECT 1 WHERE status IS NOT NULL;", false},
	} {
		got := len(taggedIndexes([]string{schema, tc.sql})) > 0
		if got != tc.tagged {
			t.Errorf("%s: tagged = %v, want %v", name, got, tc.tagged)
		}
	}
	// a column made nullable again is no tag; one made NOT NULL later is
	dropped := schema + "ALTER TABLE s.t ALTER COLUMN status DROP NOT NULL;\nCREATE INDEX i ON s.t (a) WHERE status IS NOT NULL;"
	if len(taggedIndexes([]string{dropped})) != 0 {
		t.Errorf("a column that DROP NOT NULL made nullable is tagged")
	}
}
