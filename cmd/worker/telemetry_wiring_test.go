package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"testing"
)

// callsIn reports which of the package-qualified calls want (as "pkg.Func") main.go's run makes.
func callsIn(t *testing.T, src string, want ...string) map[string]bool {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "main.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	wanted := map[string]bool{}
	for _, w := range want {
		wanted[w] = true
	}
	found := map[string]bool{}
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Name.Name != "run" || fd.Body == nil {
			continue
		}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
				if pkg, ok := sel.X.(*ast.Ident); ok && wanted[pkg.Name+"."+sel.Sel.Name] {
					found[pkg.Name+"."+sel.Sel.Name] = true
				}
			}
			return true
		})
	}
	return found
}

// Review ops minor: the worker registers both dead-letter and saga gauges and builds its River client
// through jobs.NewClient, the one constructor that installs the counting error handler
// (jobs TestJobsErrorHandler_*): a worker that forgot one would page on nothing.
func TestWorker_RegistersTheGaugesAndTheRiverErrorHandler(t *testing.T) {
	t.Parallel()
	want := []string{"messaging.RegisterDeadLetterGauges", "messaging.RegisterSagaStallGauge", "jobs.NewClient"}
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	got := callsIn(t, string(src), want...)
	for _, w := range want {
		if !got[w] {
			t.Errorf("run does not call %s", w)
		}
	}
	// the negative fixture: a run that forgot all three
	if got := callsIn(t, "package main\nfunc run() { messaging.Other() }\n", want...); len(got) != 0 {
		t.Fatalf("the scan found %v in a run that calls none", got)
	}
}
