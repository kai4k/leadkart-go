package listsqlgen

import (
	"bytes"
	"fmt"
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
	Desc      bool
	Seek      string   // the conditions of the walk's own index, without the keyset
	Residuals []string // each a boolean expression over the alias s, ANDed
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
		op, dir := ">", "ASC"
		if st.Desc {
			op, dir = "<", "DESC"
		}
		if err := tmpl.Execute(&b, map[string]any{
			"Name": st.Name + suffix, "Kind": kind, "Tail": tail, "Doc": st.Doc, "Cols": strings.Join(w.Columns, ", "), "Key": st.Key, "KeyParam": st.KeyParam,
			"Op": op, "Dir": dir, "Seek": st.Seek, "Residual": strings.Join(st.Residuals, "\n            AND "), "Table": w.Table,
			"Out": prefixed("x.", w.Columns),
		}); err != nil {
			return "", err
		}
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n") + "\n", nil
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
    FROM   (SELECT {{.KeyParam}} AS {{.Key}}, sqlc.arg(cursor_id)::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(({{.Residual}}), false)::boolean AS matched
             FROM (
                 SELECT {{.Cols}}
                 FROM   {{.Table}}
                 WHERE  {{.Seek}}
                 AND    ({{.Key}}, id) {{.Op}} (c.{{.Key}}, c.id)
                 ORDER  BY {{.Key}} {{.Dir}}, id {{.Dir}}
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
                 AND    ({{.Key}}, id) {{.Op}} (w.{{.Key}}, w.id)
                 ORDER  BY {{.Key}} {{.Dir}}, id {{.Dir}}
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
