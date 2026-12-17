package listquery_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Every parser that reads a list query is reachable only through a spec, and checks the spec before
// it reads the query (re-review 4, M-5). Over the package's own sources:
//   - no exported function but a *ListSpec method takes the query (a url.Values or an http.Request,
//     under any import name, a dot import or a type the package declares over one);
//   - each exported *ListSpec method that takes it calls its receiver's live() or reads(...) before
//     its first use of the query, or hands the query first to a receiver method that does;
//   - each other exported *ListSpec method (a reader of the spec's content) calls the check too.
//
// Its fixture (testdata/readers) proves each way a reader skips the check is reported.
func TestFilters_OnlyASpecReadsTheQuery(t *testing.T) {
	t.Parallel()
	got, checked := uncheckedReaders(t, ".", ".go")
	if len(got) != 0 {
		t.Errorf("list query readers without the seal check:\n  %s", strings.Join(got, "\n  "))
	}
	if checked < 10 { // ParseSortQuery, ParseSortQueryFor and the eight filter and search parsers
		t.Fatalf("%d spec methods read a query behind the check, want at least 10", checked)
	}
	t.Run("fixture", func(t *testing.T) {
		t.Parallel()
		got, checked := uncheckedReaders(t, filepath.Join("testdata", "readers"), ".go.txt")
		want := []string{
			"DelegatesBadly: reads the query before the seal check",
			"FromRequest: reads a list query without a spec",
			"Parse: reads a list query without a spec",
			"ReadsFirst: reads the query before the seal check",
			"Skips: reads the query before the seal check",
			"Spec: reads the spec without the seal check",
		}
		if !slices.Equal(got, want) {
			t.Errorf("fixture findings:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
		}
		if checked != 2 { // Good, Delegates
			t.Errorf("fixture: %d checked query readers, want 2", checked)
		}
	})
}

// readerFile is one parsed source and the names it imports net/url and net/http under.
type readerFile struct {
	f          *ast.File
	url, http  map[string]bool
	dotQueries bool // a dot import of net/url or net/http
}

// uncheckedReaders answers the findings over the sources in dir ending in ext (tests aside), sorted,
// and how many exported *ListSpec methods read a query behind the check.
func uncheckedReaders(t *testing.T, dir, ext string) (findings []string, checked int) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var files []readerFile
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ext) || strings.HasSuffix(strings.TrimSuffix(name, ext), "_test") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		rf := readerFile{f: f, url: map[string]bool{}, http: map[string]bool{}}
		for _, im := range f.Imports {
			p := strings.Trim(im.Path.Value, `"`)
			if p != "net/url" && p != "net/http" {
				continue
			}
			switch {
			case im.Name != nil && im.Name.Name == ".":
				rf.dotQueries = true
			case im.Name != nil:
				map[string]map[string]bool{"net/url": rf.url, "net/http": rf.http}[p][im.Name.Name] = true
			default:
				map[string]map[string]bool{"net/url": rf.url, "net/http": rf.http}[p][filepath.Base(p)] = true
			}
		}
		files = append(files, rf)
	}
	local := localQueryTypes(files)
	methods := map[string]*ast.FuncDecl{} // the *ListSpec methods by name
	queries := map[*ast.FuncDecl][]string{}
	for _, rf := range files {
		for _, d := range rf.f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok {
				continue
			}
			queries[fn] = queryParams(rf, local, fn)
			if specReceiver(fn) != "" {
				methods[fn.Name.Name] = fn
			}
		}
	}
	c := checker{methods: methods, queries: queries, memo: map[string]bool{}}
	for fn, qs := range queries {
		if !fn.Name.IsExported() {
			continue
		}
		switch {
		case len(qs) > 0 && (fn.Recv == nil || specReceiver(fn) == ""):
			findings = append(findings, fn.Name.Name+": reads a list query without a spec")
		case specReceiver(fn) == "":
		case !c.checked(fn.Name.Name) && len(qs) > 0:
			findings = append(findings, fn.Name.Name+": reads the query before the seal check")
		case !c.checked(fn.Name.Name):
			findings = append(findings, fn.Name.Name+": reads the spec without the seal check")
		case len(qs) > 0:
			checked++
		}
	}
	slices.Sort(findings)
	return findings, checked
}

// isQueryType answers whether a type expression of rf is a list query: url.Values, http.Request or a
// pointer to one, or a type the package declares over one.
func isQueryType(rf readerFile, local map[string]bool, e ast.Expr) bool {
	switch x := e.(type) {
	case *ast.StarExpr:
		return isQueryType(rf, local, x.X)
	case *ast.ParenExpr:
		return isQueryType(rf, local, x.X)
	case *ast.SelectorExpr:
		id, ok := x.X.(*ast.Ident)
		return ok && ((rf.url[id.Name] && x.Sel.Name == "Values") || (rf.http[id.Name] && x.Sel.Name == "Request"))
	case *ast.Ident:
		return local[x.Name] || (rf.dotQueries && (x.Name == "Values" || x.Name == "Request"))
	}
	return false
}

// localQueryTypes are the types the package declares over a list query, through any chain of them.
func localQueryTypes(files []readerFile) map[string]bool {
	local := map[string]bool{}
	for grew := true; grew; {
		grew = false
		for _, rf := range files {
			for _, d := range rf.f.Decls {
				g, ok := d.(*ast.GenDecl)
				if !ok || g.Tok != token.TYPE {
					continue
				}
				for _, sp := range g.Specs {
					if ts := sp.(*ast.TypeSpec); !local[ts.Name.Name] && isQueryType(rf, local, ts.Type) {
						local[ts.Name.Name], grew = true, true
					}
				}
			}
		}
	}
	return local
}

// queryParams are the names of fn's parameters of a query type.
func queryParams(rf readerFile, local map[string]bool, fn *ast.FuncDecl) []string {
	var out []string
	for _, p := range fn.Type.Params.List {
		if !isQueryType(rf, local, p.Type) {
			continue
		}
		for _, n := range p.Names {
			out = append(out, n.Name)
		}
	}
	return out
}

// specReceiver is the receiver's name when fn is a ListSpec or *ListSpec method, else "".
func specReceiver(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) != 1 || len(fn.Recv.List[0].Names) != 1 {
		return ""
	}
	typ := fn.Recv.List[0].Type
	if star, ok := typ.(*ast.StarExpr); ok {
		typ = star.X
	}
	if id, ok := typ.(*ast.Ident); !ok || id.Name != "ListSpec" {
		return ""
	}
	return fn.Recv.List[0].Names[0].Name
}

// checker decides, per *ListSpec method, whether it runs the seal check before it reads the query.
type checker struct {
	methods map[string]*ast.FuncDecl
	queries map[*ast.FuncDecl][]string
	memo    map[string]bool
}

// checked: a method with a query calls its receiver's live() or reads(...) before the query's first
// use, or that first use is an argument of a call to a checked receiver method; a method without a
// query (or that never uses it) makes such a call anywhere. A cycle is unchecked.
func (c checker) checked(name string) bool {
	if done, ok := c.memo[name]; ok {
		return done
	}
	c.memo[name] = false
	fn := c.methods[name]
	recv := specReceiver(fn)
	if fn.Body == nil || recv == "_" {
		return false
	}
	params := c.queries[fn]
	firstUse := token.NoPos
	var gates []ast.Node // seal calls, and calls to checked receiver methods
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.Ident:
			if slices.Contains(params, x.Name) && (firstUse == token.NoPos || x.Pos() < firstUse) {
				firstUse = x.Pos()
			}
		case *ast.CallExpr:
			sel, ok := x.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if id, isRecv := sel.X.(*ast.Ident); isRecv && id.Name == recv {
				if m := sel.Sel.Name; m == "live" || m == "reads" || (m != name && c.methods[m] != nil && c.checked(m)) {
					gates = append(gates, x)
				}
			}
		}
		return true
	})
	ok := slices.ContainsFunc(gates, func(g ast.Node) bool {
		return firstUse == token.NoPos || g.End() <= firstUse || (g.Pos() <= firstUse && firstUse < g.End())
	})
	c.memo[name] = ok
	return ok
}
