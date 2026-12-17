package architecture_test

import (
	"go/ast"
	"path"
	"regexp"
	"strings"
	"testing"
)

// ADR 00NN (list sort and filter): one list-key namespace. Every module's lists are declared by its
// ports `ListSpecs()` and reach the one registry, cmd/internal/listregistry, which the OpenAPI check
// (TestListSpecs_MatchOpenAPISortEnums) and saved views read. A module whose ListSpecs the registry
// does not call would escape both: its lists' keys, sorts and OpenAPI enums would go unchecked.

const listRegistryFile = "cmd/internal/listregistry/registry.go"

var listSpecsFileRE = regexp.MustCompile(`^internal/([a-z]+)/ports/listspecs\.go$`)

func TestArch_EveryListSpecsIsRegistered(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_EveryListSpecsIsRegistered", checkEveryListSpecsIsRegistered)
}

// checkEveryListSpecsIsRegistered reports "internal/<m>/ports/listspecs.go:unregistered" for a module
// ports package that declares `func ListSpecs()` the registry never calls,
// "internal/<m>/ports/<file>:ListSpecs-outside-listspecs.go" for a ListSpecs declared elsewhere, and
// what checkListSpecConstruction finds by type: a spec built anywhere but a module's
// ports/listspecs.go, a kernel package under internal/common (a builder the modules call from their
// listspecs.go, by rule; it holds no spec itself) or the registry file (the web-only lists), a write
// into a spec's fields there, and a spec in a listspecs.go that ListSpecs never reaches; the scan
// fails rather than pass blind on a parse, package-name or type error. Such a spec never reaches the registry, so its keys and OpenAPI enum
// would go unchecked.
func checkEveryListSpecsIsRegistered(t *testing.T, root, ext string) []finding {
	t.Helper()
	declared := map[string]string{} // module -> its listspecs.go
	var out []finding
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		if !strings.Contains(rel, "/ports/") || !strings.Contains(string(src), "func ListSpecs(") {
			return
		}
		f := parseSource(t, rel, src)
		if f == nil || !declaresFunc(f, "ListSpecs") {
			return
		}
		m := listSpecsFileRE.FindStringSubmatch(rel)
		if m == nil {
			out = append(out, finding{key: rel + ":ListSpecs-outside-listspecs.go", msg: "a module declares its lists in ports/listspecs.go, one ListSpecs per module"})
			return
		}
		declared[m[1]] = rel
	})
	out = append(out, checkListSpecConstruction(t, root, ext)...)
	called := map[string]bool{}
	walkSources(t, root, "cmd", ext, false, func(rel string, src []byte) {
		if rel != listRegistryFile {
			return
		}
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		imports := importsByName(f)
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "ListSpecs" {
				return true
			}
			if id, ok := sel.X.(*ast.Ident); ok {
				if p := imports[id.Name]; strings.HasPrefix(p, goModule+"internal/") && path.Base(p) == "ports" {
					called[path.Base(path.Dir(p))] = true
				}
			}
			return true
		})
	})
	for m, rel := range declared {
		if !called[m] {
			out = append(out, finding{key: rel + ":unregistered", msg: "the list registry (" + listRegistryFile + ") does not take " + m + "'s ListSpecs: its keys and OpenAPI sort enums would go unchecked"})
		}
	}
	return out
}

func declaresFunc(f *ast.File, name string) bool {
	for _, d := range f.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == name {
			return true
		}
	}
	return false
}
