package architecture_test

import (
	"go/ast"
	"go/token"
	"path"
	"regexp"
	"strings"
	"testing"
)

// ADR 00NN (list sort and filter) §4: one list-key namespace. Every module's lists are declared by its
// ports `ListSpecs()` and reach the one registry, cmd/internal/listregistry, which the OpenAPI check
// (TestListSpecs_MatchOpenAPISortEnums) and saved views read, and which cmd/api and cmd/worker seal at
// startup: a list parses only through its sealed instance (listquery.Seal; a copy, a change after the
// seal or a spec never registered is refused at runtime). This gate is the syntactic part: what a
// parser can prove without types.

const listRegistryFile = "cmd/internal/listregistry/registry.go"

// listQueryPath is the import path of the kernel leaf that declares ListSpec.
const listQueryPath = goModule + "internal/common/listquery"

var listSpecsFileRE = regexp.MustCompile(`^internal/([a-z]+)/ports/listspecs\.go$`)

func TestArch_EveryListSpecsIsRegistered(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_EveryListSpecsIsRegistered", checkEveryListSpecsIsRegistered)
}

// checkEveryListSpecsIsRegistered reports
//   - "internal/<m>/ports/listspecs.go:unregistered" for a module ports package that declares
//     `func ListSpecs()` the registry never calls;
//   - "internal/<m>/ports/<file>:ListSpecs-outside-listspecs.go" for a ListSpecs declared elsewhere;
//   - "<file>:ListSpec-literal-outside-listspecs.go" / "<file>:ListSpec-new-outside-listspecs.go" for
//     a listquery.ListSpec composite literal (the spec, a pointer to one, or a slice, array or map of
//     them, under any import name or a dot import) or a new(listquery.ListSpec) anywhere but a
//     module's ports/listspecs.go, a kernel package under internal/common or the registry file;
//   - "internal/<m>/ports/listspecs.go:exports-<Name>" for any export of a listspecs.go but
//     `func ListSpecs`: no exported var, const, func, type or alias, so no other package reaches a
//     spec but through the registry.
//
// A spec built elsewhere never reaches the registry; sealing refuses it at its first use, and this
// keeps it from being written at all.
func checkEveryListSpecsIsRegistered(t *testing.T, root, ext string) []finding {
	t.Helper()
	declared := map[string]string{} // module -> its listspecs.go
	var out []finding
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		if listSpecsFileRE.MatchString(rel) {
			if f := parseSource(t, rel, src); f != nil {
				out = append(out, listSpecsExports(rel, f)...)
			}
		}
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
	for _, sub := range []string{"internal", "cmd", "scripts", "api"} {
		walkSources(t, root, sub, ext, false, func(rel string, src []byte) {
			if listSpecsFileRE.MatchString(rel) || strings.HasPrefix(rel, "internal/common/") || rel == listRegistryFile ||
				!strings.Contains(string(src), listQueryPath) {
				return
			}
			if f := parseSource(t, rel, src); f != nil {
				out = append(out, listSpecBuilds(rel, f)...)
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
			out = append(out, finding{key: rel + ":unregistered", msg: "the list registry (" + listRegistryFile + ") does not take " + m + "'s ListSpecs: its keys and OpenAPI sort enums would go unchecked, and its specs would never be sealed"})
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

// listSpecBuilds reports each spec f builds: a composite literal of listquery.ListSpec (or of a
// pointer, slice, array or map of them, whose elided elements are specs too) and new(listquery.ListSpec),
// one finding per kind.
func listSpecBuilds(rel string, f *ast.File) []finding {
	names := map[string]bool{} // the names f imports listquery under
	dot := false
	for _, im := range f.Imports {
		if strings.Trim(im.Path.Value, `"`) != listQueryPath {
			continue
		}
		switch {
		case im.Name == nil:
			names[path.Base(listQueryPath)] = true
		case im.Name.Name == ".":
			dot = true
		default:
			names[im.Name.Name] = true
		}
	}
	var isSpec func(ast.Expr) bool
	isSpec = func(e ast.Expr) bool {
		switch x := e.(type) {
		case *ast.StarExpr:
			return isSpec(x.X)
		case *ast.ArrayType:
			return isSpec(x.Elt)
		case *ast.MapType:
			return isSpec(x.Value)
		case *ast.ParenExpr:
			return isSpec(x.X)
		case *ast.SelectorExpr:
			id, ok := x.X.(*ast.Ident)
			return ok && x.Sel.Name == "ListSpec" && names[id.Name]
		case *ast.Ident:
			return dot && x.Name == "ListSpec"
		}
		return false
	}
	var literal, built bool
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CompositeLit:
			literal = literal || (x.Type != nil && isSpec(x.Type))
		case *ast.CallExpr:
			if id, ok := x.Fun.(*ast.Ident); ok && id.Name == "new" && len(x.Args) == 1 && isSpec(x.Args[0]) {
				built = true
			}
		}
		return true
	})
	const where = "a module builds its list specs only in ports/listspecs.go (or through a kernel builder it calls there): a spec built elsewhere never reaches the registry, so it is never sealed"
	var out []finding
	if literal {
		out = append(out, finding{key: rel + ":ListSpec-literal-outside-listspecs.go", msg: where})
	}
	if built {
		out = append(out, finding{key: rel + ":ListSpec-new-outside-listspecs.go", msg: where})
	}
	return out
}

// listSpecsExports reports every export of a module's listspecs.go but `func ListSpecs`: a var,
// const, type or alias, or another function. ListSpecs is a module's one way out for its specs.
func listSpecsExports(rel string, f *ast.File) []finding {
	var names []string
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil && d.Name.IsExported() && d.Name.Name != "ListSpecs" {
				names = append(names, d.Name.Name)
			}
		case *ast.GenDecl:
			if d.Tok == token.IMPORT {
				continue
			}
			for _, s := range d.Specs {
				switch s := s.(type) {
				case *ast.ValueSpec:
					for _, id := range s.Names {
						if id.IsExported() {
							names = append(names, id.Name)
						}
					}
				case *ast.TypeSpec:
					if s.Name.IsExported() {
						names = append(names, s.Name.Name)
					}
				}
			}
		}
	}
	out := make([]finding, 0, len(names))
	for _, n := range names {
		out = append(out, finding{key: rel + ":exports-" + n, msg: "a listspecs.go exports only func ListSpecs: another export would hand its specs (or their type) to code the registry never sees"})
	}
	return out
}
