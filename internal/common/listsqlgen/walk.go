package listsqlgen

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"text/template"
)

// WalkSet is a list read as a walk under the LIST SCAN BUDGET: each statement is a recursive LIMIT 1 seek over one ordered index, a step per
// index entry, with every filter the index does not serve a residual evaluated on the row the seek returns (never a condition of the seek), a
// step counter that ends the walk at scan_budget + 1 steps or once page_size rows have matched, and a last SELECT that answers the matching
// rows and the row the walk stopped at. The plan is the walk whatever the statistics say, and the reads equal the steps (the gate holds it:
// pgtest.ReadsUnder with a StepsColumn). One template renders every list's walks.
//
// The statements take these parameters beside their own: cursor_id (the keyset's tiebreak, a uuid), scan_budget, page_size and has_residual.
type WalkSet struct {
	Table      string   // FROM target, e.g. "platform.unverified_contacts"
	Columns    []string // what a step reads, `id` first (the uuid tiebreak). A step is index-only only if the index INCLUDEs these; the receipts and payments indexes include none, so each of their steps is an Index Scan plus one heap fetch (the budget bounds the fetches, not the latency of a cold heap; INCLUDE columns are the owner's call)
	Statements []WalkStatement
}

// WalkStatement is one walk: the key column its index orders by (its tiebreak is id), the cursor's parameter for it, the conditions of the
// index itself (equality, range, partial-index predicate: never a residual) and the residuals.
type WalkStatement struct {
	Name, Doc string
	Key       string // the index's ordered column
	KeyParam  string // the cursor's parameter for it, with its cast
	// Keys replaces Key and KeyParam when the index orders by several columns before the id (every one in the walk's direction, e.g. a rank and a time);
	// IDOnly is a walk ordered by the id alone (the null segment of a nullable sort). At most one of Key, Keys and IDOnly is set.
	Keys      []WalkKey
	IDOnly    bool
	Desc      bool
	Seek      string   // the conditions of the walk's own index, without the keyset
	Residuals []string // each a boolean expression over the alias s, ANDed
}

// WalkKey is one ordered column of a composite key and the cursor's parameter for it, with its cast.
type WalkKey struct{ Name, Param string }

// validate refuses a statement that does not say exactly what it orders by: one of Key (with its KeyParam), Keys or IDOnly, every key named and
// with its cursor parameter. Two at once would have the template choose silently (a Keys list used to drop a Key beside it).
func (st WalkStatement) validate() error {
	set := 0
	for _, on := range []bool{st.Key != "" || st.KeyParam != "", len(st.Keys) > 0, st.IDOnly} {
		if on {
			set++
		}
	}
	switch {
	case st.Name == "":
		return errors.New("listsqlgen: a walk statement has no name")
	case set != 1:
		return fmt.Errorf("listsqlgen: %s must order by exactly one of Key, Keys and IDOnly (%d set)", st.Name, set)
	case len(st.Keys) == 0 && !st.IDOnly && (st.Key == "" || st.KeyParam == ""):
		return fmt.Errorf("listsqlgen: %s: Key and KeyParam go together", st.Name)
	}
	for _, k := range st.Keys {
		if k.Name == "" || k.Param == "" {
			return fmt.Errorf("listsqlgen: %s: every key needs its column and its cursor parameter", st.Name)
		}
	}
	return nil
}

// CursorParams are the sqlc parameters the walk's cursor binds, in the order of the key: each key's parameter, then cursor_id. A reader's cursor must
// bind every one of them (the first page's bounds included).
func (st WalkStatement) CursorParams() []string {
	var out []string
	for _, k := range st.keys() {
		m := paramName.FindStringSubmatch(k.Param)
		if m != nil {
			out = append(out, m[1])
		}
	}
	return append(out, "cursor_id")
}

var paramName = regexp.MustCompile("sqlc\\.n?arg\\(\\s*'?([a-z_]+)'?\\s*\\)")

// keys answers the statement's ordered columns before the id.
func (st WalkStatement) keys() []WalkKey {
	switch {
	case st.IDOnly:
		return nil
	case len(st.Keys) > 0:
		return st.Keys
	}
	return []WalkKey{{st.Key, st.KeyParam}}
}

// Render answers the set's walk statements: the shipped ones, or (steps) the same walks with another last SELECT that answers every step as
// its row id and step number, each statement named with a Steps suffix. The steps variant is the same template, so a test that counts the rows
// a walk stepped over counts the rows the shipped walk steps over.
func (w WalkSet) Render(steps bool) (string, error) {
	if steps {
		return w.render(stepsTail, "Steps", ":many")
	}
	return w.render(w.productionTail(), "", ":many")
}

// RenderBatch answers the same walks as the shipped ones, each named with a Batch suffix and annotated for sqlc's batch mode (:batchmany), so a
// reader can send several walks of one list (one per customer) in a single round trip. The text of a statement is the shipped walk's, no other.
func (w WalkSet) RenderBatch() (string, error) {
	return w.render(w.productionTail(), "Batch", ":batchmany")
}

func (w WalkSet) render(tail, suffix, kind string) (string, error) {
	tmpl := template.Must(template.New("walk").Parse(walkTemplate))
	var b bytes.Buffer
	for _, st := range w.Statements {
		if err := st.validate(); err != nil {
			return "", err
		}
		op, dir := ">", "ASC"
		if st.Desc {
			op, dir = "<", "DESC"
		}
		if err := tmpl.Execute(&b, map[string]any{
			"Name": st.Name + suffix, "Kind": kind, "Tail": tail, "Doc": st.Doc, "Cols": strings.Join(w.Columns, ", "), "Op": op,
			"CursorCols": st.cursorCols(), "After": st.after("c."), "AfterW": st.after("w."), "OrderBy": st.orderBy(dir), "Tuple": st.tuple(), "Dir": dir, "Seek": st.Seek, "Residual": strings.Join(st.Residuals, "\n            AND "), "Table": w.Table,
			"Out": prefixed("x.", w.Columns),
		}); err != nil {
			return "", err
		}
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n") + "\n", nil
}

// cursorCols is the select list of the cursor row: each key from its parameter, then the id.
func (st WalkStatement) cursorCols() string {
	var parts []string
	for _, k := range st.keys() {
		parts = append(parts, k.Param+" AS "+k.Name)
	}
	return strings.Join(append(parts, "sqlc.arg(cursor_id)::uuid AS id"), ", ")
}

// after is the keyset's tuple of the walk's row and of the cursor row (prefix c. or w.), in the order of the key.
func (st WalkStatement) after(prefix string) string {
	var parts []string
	for _, k := range st.keys() {
		parts = append(parts, prefix+k.Name)
	}
	return "(" + strings.Join(append(parts, prefix+"id"), ", ") + ")"
}

func (st WalkStatement) tuple() string { return st.after("") }

func (st WalkStatement) orderBy(dir string) string {
	var parts []string
	for _, k := range st.keys() {
		parts = append(parts, k.Name+" "+dir)
	}
	return strings.Join(append(parts, "id "+dir), ", ")
}

func prefixed(p string, cols []string) string {
	out := make([]string, len(cols))
	for i, c := range cols {
		out[i] = p + c
	}
	return strings.Join(out, ", ")
}

// productionTail is the last SELECT of a shipped walk: the matching rows and the row the walk stopped at, flagged, with the steps it took.
func (w WalkSet) productionTail() string {
	return "SELECT " + prefixed("t.", w.Columns) + `,
       t.matched, (t.n = LEAST(t.total, sqlc.arg(scan_budget)::int)) AS is_last, t.total AS scanned, t.n
FROM (SELECT w.*, (count(*) OVER ())::bigint AS total FROM walk w) t
WHERE  t.n <= sqlc.arg(scan_budget)::int AND (t.matched OR t.n = LEAST(t.total, sqlc.arg(scan_budget)::int));`
}

// stepsTail is the test variant's last SELECT: every step.
const stepsTail = `SELECT w.id, w.n FROM walk w ORDER BY w.n;`

const walkTemplate = `-- name: {{.Name}} {{.Kind}}
-- {{.Doc}}
WITH RECURSIVE walk AS (
    SELECT {{.Out}}, x.matched, 1 AS n, x.matched::int AS m
    FROM   (SELECT {{.CursorCols}} OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(({{.Residual}}), false)::boolean AS matched
             FROM (
                 SELECT {{.Cols}}
                 FROM   {{.Table}}
                 WHERE  {{.Seek}}
                 AND    {{.Tuple}} {{.Op}} {{.After}}
                 ORDER  BY {{.OrderBy}}
                 LIMIT  1) s) x
    UNION ALL
    SELECT {{.Out}}, x.matched, w.n + 1, w.m + x.matched::int
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(({{.Residual}}), false)::boolean AS matched
             FROM (
                 SELECT {{.Cols}}
                 FROM   {{.Table}}
                 WHERE  {{.Seek}}
                 AND    {{.Tuple}} {{.Op}} {{.AfterW}}
                 ORDER  BY {{.OrderBy}}
                 LIMIT  1) s) x
    WHERE  w.n < CASE WHEN sqlc.arg(has_residual)::boolean THEN sqlc.arg(scan_budget)::int + 1 ELSE sqlc.arg(page_size)::int END
    AND    w.m < sqlc.arg(page_size)::int
)
{{.Tail}}
`

// Region answers the generated region of a SQL file's text (between the begin and end marker lines, the markers excluded), and where it sits:
// a file that mixes hand-written statements with generated ones keeps the generated ones between two markers.
func Region(file, begin, end string) (region string, from, to int, err error) {
	b, e := strings.Index(file, begin), strings.Index(file, end)
	if b < 0 || e < b {
		return "", 0, 0, fmt.Errorf("listsqlgen: the file has no %q ... %q region", begin, end)
	}
	from, to = b+len(begin)+1, e
	return file[from:to], from, to, nil
}

// ReplaceRegion answers file with its region between begin and end replaced by content.
func ReplaceRegion(file, begin, end, content string) (string, error) {
	_, from, to, err := Region(file, begin, end)
	if err != nil {
		return "", err
	}
	return file[:from] + content + file[to:], nil
}

// NullSegments splits a walk over a nullable first column into its two segments: the rows with a value, walked by the statement's keys, and the rows
// with none, walked by the keys that come after the column (the id alone when the column was the only key) under nullsName; the cursor says which
// segment it stands in, and the caller walks them in the sort's order, nulls first or last. The column must be the first key of the statement: a
// segment can only split on what the walk orders by first. The index of each segment is the caller's to own.
func NullSegments(st WalkStatement, col, nullsName string) (withValue, nulls WalkStatement, err error) {
	if err := st.validate(); err != nil {
		return WalkStatement{}, WalkStatement{}, err
	}
	keys := st.keys()
	if st.IDOnly || keys[0].Name != col {
		return WalkStatement{}, WalkStatement{}, fmt.Errorf("listsqlgen: %s cannot split on %q: a null segment splits on the first key of the walk", st.Name, col)
	}
	and := func(seek, cond string) string {
		if seek == "" {
			return cond
		}
		return seek + " AND " + cond
	}
	withValue = st
	withValue.Seek = and(st.Seek, col+" IS NOT NULL")
	nulls = st
	nulls.Name, nulls.Key, nulls.KeyParam = nullsName, "", ""
	nulls.Keys, nulls.IDOnly = slices.Clone(keys[1:]), len(keys) == 1
	nulls.Seek = and(st.Seek, col+" IS NULL")
	return withValue, nulls, nil
}
