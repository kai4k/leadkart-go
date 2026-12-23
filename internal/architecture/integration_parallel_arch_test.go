// integration_parallel_arch_test.go — Fitness function: integration tests run in parallel.
//
// Every integration test owns a database cloned from the migrated template (pgtest), so no test
// reads another's rows and none needs the package to run it alone. Parallel is the default; a
// test that mutates process-global state (t.Setenv, a global logger or tracer, the working
// directory) cannot be parallel and says so with `arch-test:serial — <reason>`.

package architecture_test

import (
	"go/ast"
	"strconv"
	"strings"
	"testing"
)

// TestArch_IntegrationTestsParallelByDefault asserts every top-level integration Test* calls
// t.Parallel() first-level, or carries an `arch-test:serial — <reason>` comment above it.
func TestArch_IntegrationTestsParallelByDefault(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_IntegrationTestsParallelByDefault", checkIntegrationParallel)
}

func checkIntegrationParallel(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	seen := 0
	for _, top := range []string{"cmd", "internal"} {
		walkSources(t, root, top, ext, true, func(rel string, src []byte) {
			if !strings.HasSuffix(rel, "_test.go") || strings.HasPrefix(rel, "internal/architecture/") {
				return
			}
			if !isIntegrationTestFile(src) && !strings.HasSuffix(rel, "_integration_test.go") {
				return
			}
			f := parseSource(t, rel, src)
			if f == nil {
				return
			}
			seen++
			for _, decl := range f.Decls {
				fd, ok := decl.(*ast.FuncDecl)
				if !ok || fd.Body == nil || fd.Recv != nil || !strings.HasPrefix(fd.Name.Name, "Test") || fd.Name.Name == "TestMain" {
					continue
				}
				if callsParallel(fd.Body) {
					continue
				}
				if fd.Doc != nil && strings.Contains(fd.Doc.Text(), "arch-test:serial —") {
					continue
				}
				out = append(out, finding{key: rel + ":" + strconv.Itoa(lineAt(f, src, fd.Pos())), msg: fd.Name.Name + " does not call t.Parallel() — every test owns its database, so run in parallel; if it mutates process-global state, say `arch-test:serial — <reason>` in its doc comment"})
			}
		})
	}
	if seen == 0 {
		t.Fatalf("walked no integration test source under cmd or internal — the scope moved; a gate that reads nothing passes nothing")
	}
	return out
}

// callsParallel reports whether t.Parallel() is a top-level statement of the body.
func callsParallel(body *ast.BlockStmt) bool {
	for _, st := range body.List {
		es, ok := st.(*ast.ExprStmt)
		if !ok {
			continue
		}
		call, ok := es.X.(*ast.CallExpr)
		if !ok {
			continue
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Parallel" {
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == "t" {
				return true
			}
		}
	}
	return false
}
