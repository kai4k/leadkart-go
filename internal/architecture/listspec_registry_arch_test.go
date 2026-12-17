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
// "<file>:ListSpec-literal-outside-listspecs.go" for a listquery.ListSpec built anywhere but a module's
// ports/listspecs.go, a kernel package under internal/common (a builder the modules call from their
// ListSpecs, by rule) or the registry file (the web-only lists): a spec kept elsewhere, a package var
// say, never reaches the registry, so its keys and OpenAPI enum would go unchecked.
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
	for _, sub := range []string{"internal", "cmd"} {
		walkSources(t, root, sub, ext, false, func(rel string, src []byte) {
			if listSpecsFileRE.MatchString(rel) || strings.HasPrefix(rel, "internal/common/") || rel == listRegistryFile ||
				!strings.Contains(string(src), "ListSpec") {
				return
			}
			if f := parseSource(t, rel, src); f != nil && buildsListSpec(f) {
				out = append(out, finding{key: rel + ":ListSpec-literal-outside-listspecs.go", msg: "a module builds its list specs only in ports/listspecs.go (or through a kernel builder it calls there): a spec kept elsewhere never reaches the registry"})
			}
		})
	}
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

// buildsListSpec reports a composite literal of listquery.ListSpec in f: the spec itself, or a slice,
// array or map of them (whose elided elements are specs too).
func buildsListSpec(f *ast.File) bool {
	imports := importsByName(f)
	isSpec := func(e ast.Expr) bool {
		sel, ok := e.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "ListSpec" {
			return false
		}
		id, ok := sel.X.(*ast.Ident)
		return ok && imports[id.Name] == goModule+"internal/common/listquery"
	}
	found := false
	ast.Inspect(f, func(n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		if !ok || found {
			return !found
		}
		switch typ := lit.Type.(type) {
		case *ast.ArrayType:
			found = isSpec(typ.Elt)
		case *ast.MapType:
			found = isSpec(typ.Value)
		default:
			found = isSpec(typ)
		}
		return !found
	})
	return found
}
