package architecture_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"path"
	"slices"
	"strings"
	"testing"
)

// The type-based half of TestArch_EveryListSpecsIsRegistered (ADR 00NN §4): a list spec is built only
// in a module's ports/listspecs.go, in a kernel package under internal/common (a builder the modules
// call from there) or in the registry file, and every spec a listspecs.go keeps reaches its
// ListSpecs. Packages are type-checked from source, so an alias, a dot import or an elided element
// type cannot hide a spec. Only listquery and the internal/common packages that import it are loaded
// from source; every other import is faked by path (scanImporter), which is all the scan needs.

const listQueryPath = goModule + "internal/common/listquery"

// listSpecScan type-checks the walked tree's packages that can build a spec.
type listSpecScan struct {
	fset   *token.FileSet
	dirs   map[string][]sourceFile // slash dir -> its non-test sources
	kernel map[string]bool         // dirs loaded from source: listquery and the internal/common packages importing it
	cache  map[string]*types.Package
}

// checkListSpecConstruction reports, outside a module's ports/listspecs.go, internal/common and the
// registry file: "<file>:ListSpec-literal-outside-listspecs.go" for a composite literal, a new() or a
// conversion whose type holds a listquery.ListSpec; "<file>:ListSpec-var-outside-listspecs.go" for a
// var or struct field declared of such a type (a parameter or a short variable declaration builds
// nothing); "<file>:ListSpec-type-outside-listspecs.go" for a type declared as one (an alias or a
// copy of the struct); "<file>:ListSpec-builder-outside-listspecs.go" for a call to an internal/common
// function that answers one. In a listspecs.go it reports "<file>:<var>-not-in-ListSpecs" for a
// package-level var holding a spec, or function answering one, that ListSpecs does not reach
// (directly or through the file's other declarations).
func checkListSpecConstruction(t *testing.T, root, ext string) []finding {
	t.Helper()
	s := &listSpecScan{fset: token.NewFileSet(), dirs: map[string][]sourceFile{}, kernel: map[string]bool{}, cache: map[string]*types.Package{}}
	for _, sub := range []string{"internal", "cmd"} {
		walkSources(t, root, sub, ext, false, func(rel string, src []byte) {
			s.dirs[path.Dir(rel)] = append(s.dirs[path.Dir(rel)], sourceFile{rel: rel, src: src})
		})
	}
	s.kernel[strings.TrimPrefix(listQueryPath, goModule)] = true
	for dir, files := range s.dirs {
		if strings.HasPrefix(dir, "internal/common/") && slices.ContainsFunc(files, func(f sourceFile) bool { return importsPath(f.src, listQueryPath) }) {
			s.kernel[dir] = true
		}
	}
	seen := map[string]bool{}
	var out []finding
	add := func(rel, kind, msg string) {
		if key := rel + ":" + kind; !seen[key] {
			seen[key] = true
			out = append(out, finding{key: key, msg: msg})
		}
	}
	for _, dir := range slices.Sorted(maps.Keys(s.dirs)) {
		if strings.HasPrefix(dir, "internal/common/") || !s.mayBuildSpecs(dir) {
			continue
		}
		s.scanPackage(t, dir, add)
	}
	return out
}

// mayBuildSpecs reports whether a file of dir imports listquery or a kernel package built on it.
func (s *listSpecScan) mayBuildSpecs(dir string) bool {
	for _, f := range s.dirs[dir] {
		for k := range s.kernel {
			if importsPath(f.src, goModule+k) {
				return true
			}
		}
	}
	return false
}

// importsPath is a cheap pre-filter: the quoted import path appears in src.
func importsPath(src []byte, p string) bool { return strings.Contains(string(src), `"`+p+`"`) }

func (s *listSpecScan) Import(p string) (*types.Package, error) {
	dir := strings.TrimPrefix(p, goModule)
	if !strings.HasPrefix(p, goModule) || !s.kernel[dir] {
		return scanImporter{}.Import(p)
	}
	if pkg, ok := s.cache[p]; ok {
		return pkg, nil
	}
	files := s.parse(dir)
	conf := types.Config{Importer: s, Error: func(error) {}, FakeImportC: true}
	pkg, _ := conf.Check(p, s.fset, files, nil) // a faked import leaves benign errors; the spec types resolve
	s.cache[p] = pkg
	return pkg, nil
}

func (s *listSpecScan) parse(dir string) []*ast.File {
	var files []*ast.File
	for _, f := range s.dirs[dir] {
		if parsed, err := parser.ParseFile(s.fset, f.rel, f.src, 0); err == nil {
			files = append(files, parsed)
		}
	}
	return files
}

// scanPackage type-checks one package and reports what it builds where.
func (s *listSpecScan) scanPackage(t *testing.T, dir string, add func(rel, kind, msg string)) {
	t.Helper()
	files := s.parse(dir)
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}}
	conf := types.Config{Importer: s, Error: func(error) {}, FakeImportC: true}
	_, _ = conf.Check(goModule+dir, s.fset, files, info)
	const where = "a module builds its list specs only in ports/listspecs.go (or through a kernel builder it calls there): a spec built elsewhere never reaches the registry"
	for _, f := range files {
		rel := s.fset.Position(f.Package).Filename
		if listSpecsFileRE.MatchString(rel) {
			s.reportOrphans(f, info, func(name string) {
				add(rel, name+"-not-in-ListSpecs", "ListSpecs does not return this spec: it never reaches the registry")
			})
			continue
		}
		if rel == listRegistryFile {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CompositeLit:
				if holdsListSpec(info.TypeOf(n)) {
					add(rel, "ListSpec-literal-outside-listspecs.go", where)
				}
			case *ast.CallExpr:
				s.checkCall(n, info, rel, add, where)
			case *ast.ValueSpec:
				for _, name := range n.Names {
					if obj := info.Defs[name]; obj != nil && holdsListSpec(obj.Type()) {
						add(rel, "ListSpec-var-outside-listspecs.go", where)
					}
				}
			case *ast.StructType:
				for _, field := range n.Fields.List {
					if holdsListSpec(info.TypeOf(field.Type)) {
						add(rel, "ListSpec-var-outside-listspecs.go", where)
					}
				}
			case *ast.TypeSpec:
				if obj := info.Defs[n.Name]; obj != nil && (holdsListSpec(obj.Type()) || s.copiesListSpec(obj.Type())) {
					add(rel, "ListSpec-type-outside-listspecs.go", where)
				}
			}
			return true
		})
	}
}

// checkCall reports new(spec), a conversion to a spec type and a call to a kernel builder.
func (s *listSpecScan) checkCall(call *ast.CallExpr, info *types.Info, rel string, add func(rel, kind, msg string), where string) {
	fun := info.Types[call.Fun]
	switch {
	case fun.IsType() && holdsListSpec(fun.Type):
		add(rel, "ListSpec-literal-outside-listspecs.go", where)
		return
	case fun.IsBuiltin():
		if id, ok := ast.Unparen(call.Fun).(*ast.Ident); ok && id.Name == "new" && len(call.Args) == 1 && holdsListSpec(info.TypeOf(call.Args[0])) {
			add(rel, "ListSpec-literal-outside-listspecs.go", where)
		}
		return
	}
	var id *ast.Ident
	switch f := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		id = f
	case *ast.SelectorExpr:
		id = f.Sel
	}
	fn, ok := info.Uses[id].(*types.Func)
	if !ok || fn.Pkg() == nil || !strings.HasPrefix(fn.Pkg().Path(), goModule+"internal/common/") {
		return
	}
	if resultsHoldListSpec(fn) {
		add(rel, "ListSpec-builder-outside-listspecs.go", where)
	}
}

// reportOrphans calls orphan for each package-level var of f holding a spec, and each function of f
// answering one, that ListSpecs does not reach through the package-level declarations of f.
func (s *listSpecScan) reportOrphans(f *ast.File, info *types.Info, orphan func(name string)) {
	decls := map[types.Object]ast.Node{}
	var specVars []*ast.Ident
	var start types.Object
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if obj := info.Defs[d.Name]; obj != nil {
				decls[obj] = d
				if d.Recv == nil && d.Name.Name == "ListSpecs" {
					start = obj
				} else if fn, ok := obj.(*types.Func); ok && d.Recv == nil && resultsHoldListSpec(fn) {
					specVars = append(specVars, d.Name)
				}
			}
		case *ast.GenDecl:
			for _, sp := range d.Specs {
				vs, ok := sp.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for _, name := range vs.Names {
					if obj := info.Defs[name]; obj != nil {
						decls[obj] = vs
						if holdsListSpec(obj.Type()) {
							specVars = append(specVars, name)
						}
					}
				}
			}
		}
	}
	reached := map[types.Object]bool{}
	queue := []types.Object{start}
	for len(queue) > 0 {
		obj := queue[0]
		queue = queue[1:]
		if obj == nil || reached[obj] {
			continue
		}
		reached[obj] = true
		if node := decls[obj]; node != nil {
			ast.Inspect(node, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok {
					if used := info.Uses[id]; used != nil && decls[used] != nil {
						queue = append(queue, used)
					}
				}
				return true
			})
		}
	}
	for _, name := range specVars {
		if !reached[info.Defs[name]] {
			orphan(name.Name)
		}
	}
}

// resultsHoldListSpec reports a function that answers a spec.
func resultsHoldListSpec(fn *types.Func) bool {
	for v := range fn.Signature().Results().Variables() {
		if holdsListSpec(v.Type()) {
			return true
		}
	}
	return false
}

// holdsListSpec reports a listquery.ListSpec, a pointer to one, or a slice, array, map or channel of
// those (through aliases).
func holdsListSpec(t types.Type) bool {
	switch x := types.Unalias(t).(type) {
	case *types.Named:
		obj := x.Obj()
		return obj.Pkg() != nil && obj.Pkg().Path() == listQueryPath && obj.Name() == "ListSpec"
	case *types.Pointer:
		return holdsListSpec(x.Elem())
	case *types.Slice:
		return holdsListSpec(x.Elem())
	case *types.Array:
		return holdsListSpec(x.Elem())
	case *types.Map:
		return holdsListSpec(x.Elem())
	case *types.Chan:
		return holdsListSpec(x.Elem())
	}
	return false
}

// copiesListSpec reports a defined type whose underlying struct is ListSpec's, `type mine
// listquery.ListSpec`: its literals would not be ListSpec literals.
func (s *listSpecScan) copiesListSpec(t types.Type) bool {
	named, ok := types.Unalias(t).(*types.Named)
	lq := s.cache[listQueryPath]
	if !ok || holdsListSpec(named) || lq == nil {
		return false
	}
	spec := lq.Scope().Lookup("ListSpec")
	return spec != nil && types.Identical(named.Underlying(), spec.Type().Underlying())
}
