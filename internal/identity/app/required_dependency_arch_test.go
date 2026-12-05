// required_dependency_arch_test.go — a dependency that decides whether a route is safe is a
// constructor argument, never an optional setter (account recovery re-review 4 R4 and its
// follow-through).
//
// An attempt budget (AttemptLimiter) that a handler takes through a With… setter is nil unless
// the composition root remembers to call it, and a nil budget is "unlimited": the route is open
// as an address oracle or a temporary-password mint and every test stays green. The same goes
// for the email-change rerouter of a role assignment: without it a member made an owner keeps a
// pending request their company can still decide. So these are required arguments of the
// constructor, which panics on nil (NewReactivateUserHandler is the pattern), and no command
// handler may take one through a method.

package app_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// requiredAtConstruction are the parameter types a command handler takes only in its New…
// constructor.
var requiredAtConstruction = map[string]string{
	"AttemptLimiter":      "the attempt budget is required: a nil budget is an unlimited route",
	"EmailChangeRerouter": "the rerouter is required: a role change without it leaves a stale pending email-change request",
	"EmailChangeLeavers":  "the leavers are required: a deactivation without them leaves a leaver's email-change request pending",
}

func TestArch_CommandHandlersTakeTheirBudgetAndRerouterAtConstruction(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob(filepath.Join("command", "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no command files: %v", err)
	}
	fset := token.NewFileSet()
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, perr := parser.ParseFile(fset, path, nil, 0)
		if perr != nil {
			t.Errorf("parse %s: %v", path, perr)
			continue
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || !fn.Name.IsExported() || strings.HasPrefix(fn.Name.Name, "New") {
				continue // functions, and methods that build a handler (NewCreate), may take them
			}
			for _, field := range fn.Type.Params.List {
				id, ok := field.Type.(*ast.Ident)
				if !ok {
					continue
				}
				if why, bad := requiredAtConstruction[id.Name]; bad {
					t.Errorf("%s: method %s takes a %s: %s; make it a constructor argument that panics on nil",
						path, fn.Name.Name, id.Name, why)
				}
			}
		}
	}
}
