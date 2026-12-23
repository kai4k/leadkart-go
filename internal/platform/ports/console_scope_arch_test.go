package ports_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

// Every route of the supply console is wrapped in authn.RejectTenantScope: an operator who entered a company's scope never
// reaches the platform's queue. The test reads the router's own route list, so a route added without the wrapper fails here
// (and the http's table fails for a route it has no row for).
func TestArch_EveryConsoleRouteRejectsTenantScope(t *testing.T) {
	t.Parallel()
	f, err := parser.ParseFile(token.NewFileSet(), "http.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) != 2 {
			return true
		}
		if sel, isSel := call.Fun.(*ast.SelectorExpr); !isSel || sel.Sel.Name != "Handle" {
			return true
		}
		lit, ok := call.Args[0].(*ast.BasicLit)
		if !ok || !strings.Contains(lit.Value, " /api/v1/platform/unverified-contacts") {
			return true
		}
		seen++
		outer, isCall := call.Args[1].(*ast.CallExpr)
		sel, isSel := ast.Expr(nil), false
		if isCall {
			sel, isSel = outer.Fun.(*ast.SelectorExpr)
		}
		if !isSel || sel.(*ast.SelectorExpr).Sel.Name != "RejectTenantScope" {
			t.Errorf("%s is not wrapped in authn.RejectTenantScope: an operator inside a company's scope would reach the console", lit.Value)
		}
		return true
	})
	if seen < 10 {
		t.Errorf("found %d console routes, want at least 10: the scan lost them", seen)
	}
}
