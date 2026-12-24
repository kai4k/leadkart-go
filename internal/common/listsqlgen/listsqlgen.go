// Package listsqlgen writes the statements of a keyset-paged list (and, in walk.go, the budgeted seek walks every list under the LIST SCAN BUDGET reads) and the Go mapping from a list's own
// arguments to each statement's sqlc parameters, from three inputs: one filter block, one select list and
// a table of sorts. A list's spec lives beside the list (its own `go generate` main package); a test there
// regenerates in memory and fails on any difference, so the output is never edited by hand and one filter
// is one edit.
//
// Every statement binds its keyset bound (the first page included) and the filter block, whose optional
// arms are `(narg IS NULL OR ...)`: the reader runs custom plans, so the planner folds them away per call.
package listsqlgen

import (
	"bytes"
	"fmt"
	"go/format"
	"regexp"
	"strings"
	"text/template"
)

// Spec is one list: where it reads, what it selects, the filter every statement carries and its statements.
type Spec struct {
	Command    string // the generating command, named in the Code generated line (e.g. "go generate ./internal/crm/adapters")
	Banner     string // the comment block under that line, SQL comment text without the leading `-- `
	Table      string // FROM target, e.g. "crm.crm_leads"
	Columns    string // the select list, as the sqlc model's columns in order
	Tenant     string // the tenant column, bound to sqlc.arg('tenant_id')
	Filter     string // the filter block: lines starting `AND  `, shared by every statement
	Cursor     map[string]string
	Statements []Statement
	// Walks, when it has statements, are the list's budgeted walks (see [WalkSet]): rendered after Statements together with their :batchmany twins, and
	// mapped by GoArgs like the rest. Its Table and Columns are its own.
	Walks WalkSet
	Go    GoMapping
}

// GoMapping names what the mapping file converts: the list's argument type (a field per sqlc parameter,
// the parameter's sqlc field name) into each statement's sqlc Params in the db package.
type GoMapping struct {
	Package string // the adapter package
	DBPath  string // import path of the sqlc package
	Args    string // the argument type, a method receiver
}

// Statement is one sqlc query: a name, extra fixed predicates and its keyset order.
type Statement struct {
	Name  string
	Doc   string   // comment lines under `-- name:`
	Where []string // fixed predicates (no parameter order matters: the mapping is generated)
	Order []string // the order columns, the last one the unique tiebreak
	Desc  bool
	// Fenced orders the filtered rows outside a MATERIALIZED expression (a filter that keeps few rows is read from its own side).
	Fenced bool
	// Seek, when set, renders the statement as a recursive walk of the index range it pins (e.g. `owner_id = ...`): every step a LIMIT 1
	// seek after the previous row (the first after the cursor), the filter block in each, at most page_size steps, then the walked
	// rows read by key. The order is exactly two columns, a time and the id tiebreak. The plan is the walk, whatever the planner
	// prices the range at.
	Seek string
	// Filter replaces the spec's filter block for this statement when set.
	Filter string
	// Unordered is a bounded read of the matches in no order: no keyset and no ORDER BY, the first page_size rows the predicates find
	// (the caller orders them). Order, Desc and Fenced are not used.
	Unordered bool
	// Count counts the matches up to sqlc.arg('row_cap') (:one). Order, Desc and Fenced are not used.
	Count bool
}

// Sort is one offered sort of a list: its order columns and, when its first column can be NULL, that
// column, whose non-null rows and null rows are two statements (a cursor carries which segment it is in).
type Sort struct {
	Key      string // statement name part, e.g. "LastContacted"
	Desc     bool
	Order    []string
	Nullable string
	// Filter replaces the spec's filter block in this sort's statements when set.
	Filter string
}

// Statements expands sorts into statements named prefix + Key + Asc|Desc, plus a `Nulls` statement
// (prefix + Key + Nulls + Asc|Desc, ordered by id) for each nullable sort.
func Statements(prefix string, sorts []Sort) []Statement {
	var out []Statement
	for _, s := range sorts {
		dir := "Asc"
		if s.Desc {
			dir = "Desc"
		}
		st := Statement{Name: prefix + s.Key + dir, Doc: "Sort " + strings.ToLower(s.Key) + ":" + strings.ToLower(dir) + ".", Order: s.Order, Desc: s.Desc, Filter: s.Filter}
		if s.Nullable != "" {
			st.Where = []string{s.Nullable + " IS NOT NULL"}
			out = append(out, st)
			out = append(out, Statement{
				Name:  prefix + s.Key + "Nulls" + dir,
				Doc:   "The null segment of " + s.Key + ": the rows with no " + s.Nullable + ", by id; the cursor's z flag says the walk is here, and only its id is compared.",
				Where: []string{s.Nullable + " IS NULL"}, Order: []string{"id"}, Desc: s.Desc, Filter: s.Filter,
			})
			continue
		}
		out = append(out, st)
	}
	return out
}

var paramRe = regexp.MustCompile(`sqlc\.n?arg\(\s*'?([a-z_]+)'?\s*\)`) // quoted (the filter blocks) or bare (the walk template's own)

// SQL renders the statements file.
func (s Spec) SQL() (string, error) {
	var b strings.Builder
	b.WriteString("-- Code generated by " + s.Command + "; DO NOT EDIT.\n")
	for l := range strings.SplitSeq(strings.TrimSpace(s.Banner), "\n") {
		b.WriteString(strings.TrimRight("-- "+l, " ") + "\n")
	}
	for _, st := range s.Statements {
		q, err := s.statement(st)
		if err != nil {
			return "", err
		}
		b.WriteString("\n" + q)
	}
	if len(s.Walks.Statements) > 0 {
		one, err := s.Walks.Render(false)
		if err != nil {
			return "", err
		}
		batch, err := s.Walks.RenderBatch()
		if err != nil {
			return "", err
		}
		b.WriteString("\n" + one + "\n" + batch)
	}
	return b.String(), nil
}

func (s Spec) statement(st Statement) (string, error) {
	if st.Unordered || st.Count {
		tmpl := unorderedTmpl
		if st.Count {
			tmpl = countTmpl
		}
		var out bytes.Buffer
		err := tmpl().Execute(&out, map[string]any{
			"Name": st.Name, "Doc": strings.Split(strings.TrimSpace(st.Doc), "\n"), "Columns": s.Columns, "Table": s.Table,
			"Tenant": s.Tenant, "Where": st.Where, "Filter": strings.Trim(cmpOr(st.Filter, s.Filter), "\n"),
		})
		return out.String(), err
	}
	if len(st.Order) == 0 {
		return "", fmt.Errorf("listsqlgen: %s has no order columns", st.Name)
	}
	cols := make([]string, len(st.Order))
	bounds := make([]string, len(st.Order))
	for i, c := range st.Order {
		p, ok := s.Cursor[c]
		if !ok {
			return "", fmt.Errorf("listsqlgen: %s orders by %q, which has no cursor parameter", st.Name, c)
		}
		cols[i], bounds[i] = c, p
	}
	op := ">"
	dir := "ASC"
	if st.Desc {
		op, dir = "<", "DESC"
	}
	keyset := cols[0] + " " + op + " " + bounds[0]
	if len(cols) > 1 {
		keyset = "(" + strings.Join(cols, ", ") + ") " + op + " (" + strings.Join(bounds, ", ") + ")"
	}
	order := make([]string, len(cols))
	for i, c := range cols {
		order[i] = c + " " + dir
	}
	filter := strings.Trim(cmpOr(st.Filter, s.Filter), "\n")
	if st.Seek != "" {
		if len(cols) != 2 {
			return "", fmt.Errorf("listsqlgen: %s seeks an order of exactly two columns, got %d", st.Name, len(cols))
		}
		var out bytes.Buffer
		err := walkTmpl().Execute(&out, map[string]any{
			"Name": st.Name, "Doc": strings.Split(strings.TrimSpace(st.Doc), "\n"), "Columns": s.Columns, "Table": s.Table, "Tenant": s.Tenant,
			"Seek": st.Seek, "Filter": filter, "Time": cols[0], "ID": cols[1], "TimeBound": bounds[0], "IDBound": bounds[1], "Op": op, "Dir": dir,
		})
		return out.String(), err
	}
	var out bytes.Buffer
	err := stmtTmpl().Execute(&out, map[string]any{
		"Name": st.Name, "Doc": strings.Split(strings.TrimSpace(st.Doc), "\n"), "Columns": s.Columns, "Table": s.Table,
		"Fenced": st.Fenced, "Tenant": s.Tenant, "Where": st.Where, "Filter": filter, "Keyset": keyset, "Order": strings.Join(order, ", "),
	})
	return out.String(), err
}

func unorderedTmpl() *template.Template {
	return template.Must(template.New("unordered").Parse(`-- name: {{.Name}} :many
{{range .Doc}}{{if .}}-- {{.}}
{{end}}{{end}}SELECT {{.Columns}}
FROM   {{.Table}}
WHERE  {{.Tenant}} = sqlc.arg('tenant_id')::uuid
{{range .Where}}  AND  {{.}}
{{end}}{{.Filter}}
LIMIT  sqlc.arg('page_size')::int;
`))
}

func countTmpl() *template.Template {
	return template.Must(template.New("count").Parse(`-- name: {{.Name}} :one
{{range .Doc}}{{if .}}-- {{.}}
{{end}}{{end}}SELECT count(*) FROM (
  SELECT 1
  FROM   {{.Table}}
  WHERE  {{.Tenant}} = sqlc.arg('tenant_id')::uuid
{{range .Where}}    AND  {{.}}
{{end}}{{.Filter}}
  LIMIT  sqlc.arg('row_cap')::int) capped;
`))
}

func stmtTmpl() *template.Template {
	return template.Must(template.New("stmt").Parse(`-- name: {{.Name}} :many
{{range .Doc}}{{if .}}-- {{.}}
{{end}}{{end}}{{if .Fenced}}WITH filtered AS MATERIALIZED (
  SELECT {{.Columns}}
  FROM   {{.Table}}
  WHERE  {{.Tenant}} = sqlc.arg('tenant_id')::uuid
{{range .Where}}    AND  {{.}}
{{end}}{{.Filter}}
    AND  {{.Keyset}})
SELECT {{.Columns}}
FROM   filtered
ORDER  BY {{.Order}}
LIMIT  sqlc.arg('page_size')::int;
{{else}}SELECT {{.Columns}}
FROM   {{.Table}}
WHERE  {{.Tenant}} = sqlc.arg('tenant_id')::uuid
{{range .Where}}  AND  {{.}}
{{end}}{{.Filter}}
  AND  {{.Keyset}}
ORDER  BY {{.Order}}
LIMIT  sqlc.arg('page_size')::int;
{{end}}`))
}

// Params returns the sqlc parameter names of one statement in sqlc's field order (first appearance).
func Params(sql string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range paramRe.FindAllStringSubmatch(sql, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			out = append(out, m[1])
		}
	}
	return out
}

// field is sqlc's Go field name of a parameter: snake_case in Pascal case, `id` as ID.
func field(param string) string {
	var b strings.Builder
	for w := range strings.SplitSeq(param, "_") {
		if w == "id" {
			b.WriteString("ID")
			continue
		}
		b.WriteString(strings.ToUpper(w[:1]) + w[1:])
	}
	return b.String()
}

// GoArgs renders the mapping file: one method per statement copying the list's arguments into that
// statement's sqlc Params.
func (s Spec) GoArgs() ([]byte, error) {
	type stmt struct {
		Name   string
		Fields []string
	}
	var stmts []stmt
	for _, st := range s.Statements {
		q, err := s.statement(st)
		if err != nil {
			return nil, err
		}
		ps := Params(q)
		fs := make([]string, len(ps))
		for i, p := range ps {
			fs[i] = field(p)
		}
		stmts = append(stmts, stmt{Name: st.Name, Fields: fs})
	}
	for _, st := range s.Walks.Statements {
		for _, suffix := range []string{"", "Batch"} {
			one := WalkSet{Table: s.Walks.Table, Columns: s.Walks.Columns, Statements: []WalkStatement{st}}
			var q string
			var err error
			if suffix == "" {
				q, err = one.Render(false)
			} else {
				q, err = one.RenderBatch()
			}
			if err != nil {
				return nil, err
			}
			ps := Params(q)
			fs := make([]string, len(ps))
			for i, p := range ps {
				fs[i] = field(p)
			}
			stmts = append(stmts, stmt{Name: st.Name + suffix, Fields: fs})
		}
	}
	var out bytes.Buffer
	if err := goTmpl().Execute(&out, map[string]any{"Spec": s, "Stmts": stmts}); err != nil {
		return nil, err
	}
	src, err := format.Source(out.Bytes())
	if err != nil {
		return nil, fmt.Errorf("listsqlgen: format mapping: %w", err)
	}
	return src, nil
}

func goTmpl() *template.Template {
	return template.Must(template.New("go").Parse(`// Code generated by {{.Spec.Command}}; DO NOT EDIT.

package {{.Spec.Go.Package}}

import "{{.Spec.Go.DBPath}}"
{{range .Stmts}}
func (a {{$.Spec.Go.Args}}) for{{.Name}}() db.{{.Name}}Params {
	return db.{{.Name}}Params{
{{range .Fields}}		{{.}}: a.{{.}},
{{end}}	}
}
{{end}}`))
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// walkTmpl renders a Seek statement: the anchor seeks after the cursor, each step after the previous row, every seek its own
// LIMIT 1 of the pinned range with the filter block. The cursor sits behind OFFSET 0 so the anchor's seek binds it as a
// parameter (one plan shape, whatever the bound).
func walkTmpl() *template.Template {
	return template.Must(template.New("walk").Parse(`-- name: {{.Name}} :many
{{range .Doc}}{{if .}}-- {{.}}
{{end}}{{end}}WITH RECURSIVE walk AS (
    SELECT x.{{.ID}}, x.{{.Time}}, 1 AS n
    FROM   (SELECT {{.TimeBound}} AS {{.Time}}, {{.IDBound}} AS {{.ID}} OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT {{.ID}}, {{.Time}}
             FROM   {{.Table}}
             WHERE  {{.Tenant}} = sqlc.arg('tenant_id')::uuid
             AND    {{.Seek}}
{{.Filter}}
             AND    ({{.Time}}, {{.ID}}) {{.Op}} (c.{{.Time}}, c.{{.ID}})
             ORDER  BY {{.Time}} {{.Dir}}, {{.ID}} {{.Dir}}
             LIMIT  1) x
    UNION ALL
    SELECT x.{{.ID}}, x.{{.Time}}, w.n + 1
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT {{.ID}}, {{.Time}}
             FROM   {{.Table}}
             WHERE  {{.Tenant}} = sqlc.arg('tenant_id')::uuid
             AND    {{.Seek}}
{{.Filter}}
             AND    ({{.Time}}, {{.ID}}) {{.Op}} (w.{{.Time}}, w.{{.ID}})
             ORDER  BY {{.Time}} {{.Dir}}, {{.ID}} {{.Dir}}
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('page_size')::int
)
SELECT {{.Columns}}
FROM   {{.Table}}
WHERE  {{.Tenant}} = sqlc.arg('tenant_id')::uuid
  AND  {{.ID}} IN (SELECT {{.ID}} FROM walk);
`))
}
