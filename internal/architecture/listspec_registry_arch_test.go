package architecture_test

import (
	"go/ast"
	"go/token"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// ADR 0089 (list sort and filter) §4: one list-key namespace. Every module's lists are declared by its
// ports `ListSpecs()` and reach the one registry, internal/host/listregistry, which the OpenAPI check
// (TestListSpecs_MatchOpenAPISortEnums) and saved views read, and which cmd/api seals at startup: a
// list parses only through its sealed instance (listquery.Seal; a copy, a change after the seal or a
// spec never registered is refused at runtime, and the registry refuses a spec sealed anywhere but
// through it). This gate is the syntactic part: what a parser can prove without types.

const listRegistryFile = "internal/host/listregistry/registry.go"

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
//   - "<file>:Seal-outside-the-registry" for listquery.Seal named in any production source but the
//     registry file, and "<file>:ListSpec-{literal,new,var,field,type}-outside-listspecs.go" for a spec
//     built, declared or held anywhere but a module's ports/listspecs.go, a kernel package under
//     internal/common or the registry file (listSpecUses);
//   - "internal/<m>/ports/listspecs.go:exports-<Name>" for any export of a listspecs.go but
//     `func ListSpecs`: no exported var, const, func, type or alias.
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
	out = append(out, listSpecUses(t, root, ext)...)
	called := map[string]bool{}
	walkSources(t, root, "internal/host", ext, false, func(rel string, src []byte) {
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

// listSpecSource is one parsed production source that may name a spec.
type listSpecSource struct {
	rel string
	f   *ast.File
}

// listSpecUses walks every production source under internal, cmd, scripts and api (the listquery
// package itself aside) and reports, per file:
//   - "<file>:Seal-outside-the-registry" for listquery.Seal named anywhere but the registry file, called
//     or taken as a value, under any import name or a dot import (kernel packages and a module's own
//     listspecs.go included: only the registry seals, so a spec it never registered is never live);
//   - outside a module's ports/listspecs.go, a kernel package under internal/common and the registry
//     file, each way a spec is built or held: a composite literal ("ListSpec-literal-…"),
//     new(listquery.ListSpec) ("ListSpec-new-…"), a var declared with a spec type ("ListSpec-var-…",
//     a zero value filled later included), a struct field ("ListSpec-field-…") and a type declared over
//     one ("ListSpec-type-…", an alias or a definition).
//
// A spec type is listquery.ListSpec under any import name or a dot import, a pointer to it, a slice,
// array or map of them, or a type the same package declares over one (an alias in listspecs.go used
// in another file of the package included).
func listSpecUses(t *testing.T, root, ext string) []finding {
	t.Helper()
	byDir := map[string][]string{} // package dir -> its sources' rel paths
	srcs := map[string][]byte{}
	importing := map[string]bool{} // package dirs with a source importing listquery
	for _, sub := range []string{"internal", "internal/host", "cmd", "scripts", "api"} {
		walkSources(t, root, sub, ext, false, func(rel string, src []byte) {
			dir := path.Dir(rel)
			if goModule+dir == listQueryPath {
				return
			}
			byDir[dir] = append(byDir[dir], rel)
			srcs[rel] = src
			if strings.Contains(string(src), listQueryPath) {
				importing[dir] = true
			}
		})
	}
	var out []finding
	for _, dir := range slices.Sorted(maps.Keys(importing)) {
		var files []listSpecSource
		for _, rel := range byDir[dir] {
			if f := parseSource(t, rel, srcs[rel]); f != nil {
				files = append(files, listSpecSource{rel, f})
			}
		}
		local := localSpecTypes(files)
		for _, s := range files {
			out = append(out, listSpecFileUses(s.rel, s.f, local)...)
		}
	}
	return out
}

// listQueryNames are the names f imports listquery under, and whether it dot-imports it.
func listQueryNames(f *ast.File) (names map[string]bool, dot bool) {
	names = map[string]bool{}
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
	return names, dot
}

// specTypeOf answers whether a type expression of f is a spec type, local naming the package's own
// spec types.
func specTypeOf(f *ast.File, local map[string]bool) func(ast.Expr) bool {
	names, dot := listQueryNames(f)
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
			return (dot && x.Name == "ListSpec") || local[x.Name]
		}
		return false
	}
	return isSpec
}

// localSpecTypes are the package-level types a package declares over a spec type, in any of its files,
// through any chain of them.
func localSpecTypes(files []listSpecSource) map[string]bool {
	local := map[string]bool{}
	for grew := true; grew; {
		grew = false
		for _, s := range files {
			isSpec := specTypeOf(s.f, local)
			for _, d := range s.f.Decls {
				g, ok := d.(*ast.GenDecl)
				if !ok || g.Tok != token.TYPE {
					continue
				}
				for _, sp := range g.Specs {
					if ts := sp.(*ast.TypeSpec); !local[ts.Name.Name] && isSpec(ts.Type) {
						local[ts.Name.Name], grew = true, true
					}
				}
			}
		}
	}
	return local
}

// listSpecFileUses reports one file's findings (listSpecUses), one per kind.
func listSpecFileUses(rel string, f *ast.File, local map[string]bool) []finding {
	names, dot := listQueryNames(f)
	isSpec := specTypeOf(f, local)
	builds := !listSpecsFileRE.MatchString(rel) && !strings.HasPrefix(rel, "internal/common/") && rel != listRegistryFile
	kinds := map[string]bool{}
	var visit func(n ast.Node) bool
	visit = func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.SelectorExpr:
			if id, ok := x.X.(*ast.Ident); ok && names[id.Name] && x.Sel.Name == "Seal" {
				kinds["Seal"] = true
			}
			ast.Inspect(x.X, visit) // x.Sel is a field or method name, never the dot-imported Seal
			return false
		case *ast.Ident:
			kinds["Seal"] = kinds["Seal"] || (dot && x.Name == "Seal")
		case *ast.CompositeLit:
			kinds["literal"] = kinds["literal"] || (x.Type != nil && isSpec(x.Type))
		case *ast.CallExpr:
			if id, ok := x.Fun.(*ast.Ident); ok && id.Name == "new" && len(x.Args) == 1 && isSpec(x.Args[0]) {
				kinds["new"] = true
			}
		case *ast.ValueSpec:
			kinds["var"] = kinds["var"] || (x.Type != nil && isSpec(x.Type))
		case *ast.StructType:
			for _, fld := range x.Fields.List {
				kinds["field"] = kinds["field"] || isSpec(fld.Type)
			}
		case *ast.TypeSpec:
			kinds["type"] = kinds["type"] || isSpec(x.Type)
		}
		return true
	}
	ast.Inspect(f, visit)
	const where = "a module declares its list specs only in ports/listspecs.go (or through a kernel builder it calls there): a spec built or held elsewhere never reaches the registry, so it is never sealed"
	var out []finding
	if kinds["Seal"] && rel != listRegistryFile {
		out = append(out, finding{key: rel + ":Seal-outside-the-registry", msg: "only " + listRegistryFile + " calls listquery.Seal: a spec sealed anywhere else is live without the registry, its key namespace, OpenAPI and saved-view checks"})
	}
	for _, k := range []string{"literal", "new", "var", "field", "type"} {
		if kinds[k] && builds {
			out = append(out, finding{key: rel + ":ListSpec-" + k + "-outside-listspecs.go", msg: where})
		}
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
