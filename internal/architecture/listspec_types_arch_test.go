package architecture_test

import (
	"bytes"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The type-based half of TestArch_EveryListSpecsIsRegistered (ADR 00NN §4): a list spec is built only
// in a module's ports/listspecs.go, in a kernel package under internal/common (a builder the modules
// call from there, which holds no spec itself) or in the registry file, and every spec a listspecs.go
// keeps reaches its ListSpecs. Packages are type-checked from source, so an alias, a dot import or an
// elided element type cannot hide a spec. listquery and the internal/common packages built on it
// (transitively) are loaded from source; every other import is faked by path (listSpecFakeImport).
//
// The scan never passes blind: a file that does not parse, a package whose files disagree on their
// name once build constraints are applied, a type error other than a faked import's unresolved name,
// an unresolved listquery.ListSpec and a listspecs.go whose ListSpecs does not resolve are findings.

const listQueryPath = goModule + "internal/common/listquery"

// The construction rules, by name: TestListSpecConstructionRules_EachOwnsItsFixture turns each off in
// turn and expects exactly its fixture findings to go missing.
const (
	ruleLiteral    = "literal"    // a composite literal of a type holding a spec
	ruleNew        = "new"        // new(spec)
	ruleConversion = "conversion" // spec(x)
	ruleVar        = "var"        // var v spec
	ruleField      = "field"      // a struct field of a spec type
	ruleAlias      = "alias"      // type x = spec
	ruleTypeCopy   = "typecopy"   // type x spec (or a type whose underlying holds one)
	ruleBuilder    = "builder"    // a call to an internal/common function answering a spec
	ruleWrite      = "write"      // a write to a field selected through a spec (copy and mutate)
	ruleOrphanVar  = "orphanvar"  // a listspecs.go var ListSpecs does not reach
	ruleOrphanFunc = "orphanfunc" // a listspecs.go function ListSpecs does not reach
	ruleKernelVar  = "kernelvar"  // a package-level spec var under internal/common
	ruleTransitive = "transitive" // the kernel is the transitive closure over internal/common imports
)

// listSpecScan type-checks the walked tree's packages that can build a spec.
type listSpecScan struct {
	off       string // a rule turned off (tests only)
	fset      *token.FileSet
	ctxt      build.Context
	src       map[string][]byte   // rel -> source
	dirs      map[string][]string // slash dir -> its non-test sources, lexical
	parsed    map[string]*ast.File
	kernel    map[string]bool // dirs loaded from source
	cache     map[string]*types.Package
	resolved  map[string]bool // listspecs.go files whose ListSpecs resolved
	findings  []finding
	seenKinds map[string]bool
}

func (s *listSpecScan) on(rule string) bool { return s.off != rule }

func (s *listSpecScan) add(rel, kind, msg string) {
	if key := rel + ":" + kind; !s.seenKinds[key] {
		s.seenKinds[key] = true
		s.findings = append(s.findings, finding{key: key, msg: msg})
	}
}

// checkListSpecConstruction reports, outside a module's ports/listspecs.go, internal/common and the
// registry file, a spec built by each rule above ("<file>:ListSpec-<rule>-outside-listspecs.go"); in
// a listspecs.go, "<file>:<name>-not-in-ListSpecs" for a package-level var holding a spec, or a
// package-level function answering one, that ListSpecs does not reach through the file's
// declarations; under internal/common, "<file>:ListSpec-var-in-internal-common" for a package-level
// spec var; and the scan's own failures ("<file>:unparseable", ":package-name-mismatch",
// ":type-error", ":ListSpecs-unresolved", "internal/common/listquery:ListSpec-unresolved").
func checkListSpecConstruction(t *testing.T, root, ext string) []finding {
	t.Helper()
	return scanListSpecs(t, root, ext, "")
}

func scanListSpecs(t *testing.T, root, ext, off string) []finding {
	t.Helper()
	s := &listSpecScan{
		off: off, fset: token.NewFileSet(), src: map[string][]byte{}, dirs: map[string][]string{},
		parsed: map[string]*ast.File{}, kernel: map[string]bool{}, cache: map[string]*types.Package{},
		resolved: map[string]bool{}, seenKinds: map[string]bool{},
	}
	s.ctxt = build.Default
	s.ctxt.GOOS, s.ctxt.GOARCH, s.ctxt.CgoEnabled = "linux", "amd64", false
	s.ctxt.BuildTags = []string{"integration"}
	s.ctxt.JoinPath = path.Join
	s.ctxt.OpenFile = func(p string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(s.src[p])), nil }
	var listSpecFiles []string
	for _, sub := range []string{"internal", "cmd"} {
		walkSources(t, root, sub, ext, false, func(rel string, src []byte) {
			s.src[rel] = src
			s.dirs[path.Dir(rel)] = append(s.dirs[path.Dir(rel)], rel)
			if listSpecsFileRE.MatchString(rel) {
				listSpecFiles = append(listSpecFiles, rel)
			}
		})
	}
	s.findKernel()
	var candidates []string
	for _, dir := range slices.Sorted(maps.Keys(s.dirs)) {
		if !strings.HasPrefix(dir, "internal/common/") && s.importsKernel(dir) {
			candidates = append(candidates, dir)
		}
	}
	for _, dir := range slices.Sorted(maps.Keys(s.kernel)) {
		if _, err := s.Import(goModule + dir); err != nil {
			t.Fatalf("listspec scan: %v", err)
		}
	}
	for _, dir := range candidates {
		s.scanPackage(dir)
	}
	if lq := s.cache[listQueryPath]; lq == nil || lq.Scope().Lookup("ListSpec") == nil {
		s.add("internal/common/listquery", "ListSpec-unresolved", "the scan did not resolve listquery.ListSpec: it would check nothing")
	}
	if len(listSpecFiles) == 0 {
		s.add("internal", "no-listspecs.go", "the scan found no module ports/listspecs.go: it would check nothing")
	}
	for _, rel := range listSpecFiles {
		if !s.resolved[rel] {
			s.add(rel, "ListSpecs-unresolved", "the scan did not resolve this file's ListSpecs answering listquery.ListSpec values")
		}
	}
	return s.findings
}

// findKernel marks listquery and every internal/common package that imports it, directly or (unless
// the transitive rule is off) through another such package.
func (s *listSpecScan) findKernel() {
	s.kernel[strings.TrimPrefix(listQueryPath, goModule)] = true
	for grew := true; grew; {
		grew = false
		for dir := range s.dirs {
			if s.kernel[dir] || !strings.HasPrefix(dir, "internal/common/") {
				continue
			}
			direct := slices.ContainsFunc(s.dirs[dir], func(rel string) bool { return importsPath(s.src[rel], listQueryPath) })
			if direct || (s.on(ruleTransitive) && s.importsKernel(dir)) {
				s.kernel[dir], grew = true, true
			}
		}
	}
}

// importsKernel reports whether a file of dir imports a kernel package.
func (s *listSpecScan) importsKernel(dir string) bool {
	for _, rel := range s.dirs[dir] {
		for k := range s.kernel {
			if importsPath(s.src[rel], goModule+k) {
				return true
			}
		}
	}
	return false
}

// importsPath is a cheap pre-filter: the quoted import path appears in src.
func importsPath(src []byte, p string) bool { return bytes.Contains(src, []byte(`"`+p+`"`)) }

// isKernelPath reports an import path the scan loads from source.
func (s *listSpecScan) isKernelPath(p string) bool {
	return strings.HasPrefix(p, goModule) && s.kernel[strings.TrimPrefix(p, goModule)]
}

// Import loads a kernel package from source and fakes every other import.
func (s *listSpecScan) Import(p string) (*types.Package, error) {
	if !s.isKernelPath(p) {
		return listSpecFakeImport(p), nil
	}
	dir := strings.TrimPrefix(p, goModule)
	if pkg, ok := s.cache[p]; ok {
		return pkg, nil
	}
	files := s.files(dir)
	info := newListSpecInfo()
	var errs []types.Error
	conf := types.Config{Importer: s, Error: func(err error) { errs = append(errs, err.(types.Error)) }, FakeImportC: true} //nolint:errorlint,forcetypeassert // go/types reports only types.Error
	pkg, _ := conf.Check(p, s.fset, files, info)                                                                            // every error is judged below
	s.cache[p] = pkg
	s.judgeTypeErrors(errs)
	if s.on(ruleKernelVar) {
		for _, f := range files {
			for _, name := range packageVars(f) {
				if obj := info.Defs[name]; obj != nil && holdsListSpec(obj.Type()) {
					s.add(s.rel(f), "ListSpec-var-in-internal-common", "a kernel package builds specs, it does not hold one: a module reading it would use a spec its ListSpecs never returns")
				}
			}
		}
	}
	return pkg, nil
}

// listSpecFakeImport fakes a package by path, named as Go names it by default: the last element,
// without a major-version element (/v5) or a gopkg.in version (yaml.v3).
func listSpecFakeImport(p string) *types.Package {
	name := path.Base(p)
	if majorVersionRE.MatchString(name) && path.Dir(p) != "." {
		name = path.Base(path.Dir(p))
	}
	if i := strings.Index(name, ".v"); i > 0 {
		name = name[:i]
	}
	name = strings.TrimPrefix(strings.TrimSuffix(name, "-go"), "go-")
	pkg := types.NewPackage(p, name)
	pkg.MarkComplete()
	return pkg
}

var majorVersionRE = regexp.MustCompile(`^v[0-9]+$`)

func newListSpecInfo() *types.Info {
	return &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{},
		Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
}

func (s *listSpecScan) rel(f *ast.File) string { return s.fset.Position(f.Package).Filename }

// files parses every source of dir (a parse error is a finding), keeps those the build constraints
// select (linux/amd64, the default tags plus integration) and reports a file whose package name is
// not the package's.
func (s *listSpecScan) files(dir string) []*ast.File {
	var kept []*ast.File
	names := map[string]int{}
	for _, rel := range s.dirs[dir] {
		f, ok := s.parsed[rel]
		if !ok {
			var err error
			f, err = parser.ParseFile(s.fset, rel, s.src[rel], parser.ParseComments)
			if err != nil {
				s.add(rel, "unparseable", "does not parse, so the scan cannot see it: "+err.Error())
				f = nil
			}
			s.parsed[rel] = f
		}
		if f == nil {
			continue
		}
		if match, err := s.ctxt.MatchFile(path.Dir(rel), path.Base(rel)); err != nil || !match {
			continue
		}
		kept = append(kept, f)
		names[f.Name.Name]++
	}
	pkgName := ""
	for name, n := range names {
		if n > names[pkgName] || (n == names[pkgName] && name < pkgName) {
			pkgName = name
		}
	}
	return slices.DeleteFunc(kept, func(f *ast.File) bool {
		if f.Name.Name != pkgName {
			s.add(s.rel(f), "package-name-mismatch", "package "+f.Name.Name+" in package "+pkgName+" after build constraints: the type checker would drop one of them")
			return true
		}
		return false
	})
}

// undefinedQualifiedRE is the one type error a faked import leaves: a name it does not declare.
var undefinedQualifiedRE = regexp.MustCompile(`^undefined: ([A-Za-z_][A-Za-z0-9_]*)\.[A-Za-z_][A-Za-z0-9_]*$`)

// fakeImportNames maps each import of f to its local name as the scan names it: the explicit name,
// else the fake package's.
func fakeImportNames(f *ast.File) map[string]string {
	out := map[string]string{}
	for _, im := range f.Imports {
		p := strings.Trim(im.Path.Value, `"`)
		name := listSpecFakeImport(p).Name()
		if im.Name != nil {
			name = im.Name.Name
		}
		out[name] = p
	}
	return out
}

// judgeTypeErrors reports every type error but the faked-import class: "undefined: q.Name" where q
// names, in the error's file, an import the scan fakes.
func (s *listSpecScan) judgeTypeErrors(errs []types.Error) {
	for _, e := range errs {
		rel := s.fset.Position(e.Pos).Filename
		if m := undefinedQualifiedRE.FindStringSubmatch(e.Msg); m != nil {
			if f := s.parsed[rel]; f != nil {
				if p, ok := fakeImportNames(f)[m[1]]; ok && !s.isKernelPath(p) {
					continue
				}
			}
		}
		s.add(rel, "type-error", "the scan cannot type-check this file: "+e.Msg)
	}
}

// scanPackage type-checks one module package and reports what it builds where.
func (s *listSpecScan) scanPackage(dir string) {
	files := s.files(dir)
	info := newListSpecInfo()
	var errs []types.Error
	conf := types.Config{Importer: s, Error: func(err error) { errs = append(errs, err.(types.Error)) }, FakeImportC: true} //nolint:errorlint,forcetypeassert // go/types reports only types.Error
	_, _ = conf.Check(goModule+dir, s.fset, files, info)                                                                    // every error is judged below
	s.judgeTypeErrors(errs)
	for _, f := range files {
		rel := s.rel(f)
		switch {
		case listSpecsFileRE.MatchString(rel):
			s.checkListSpecsFile(f, info)
		case rel != listRegistryFile:
			s.checkConstruction(f, info)
		}
	}
}

const listSpecWhere = "a module builds its list specs only in ports/listspecs.go (or through a kernel builder it calls there): a spec built elsewhere never reaches the registry"

// checkConstruction applies every construction rule to one file outside the allowed places.
func (s *listSpecScan) checkConstruction(f *ast.File, info *types.Info) {
	rel := s.rel(f)
	flag := func(rule string) { s.add(rel, "ListSpec-"+rule+"-outside-listspecs.go", listSpecWhere) }
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CompositeLit:
			if s.on(ruleLiteral) && holdsListSpec(info.TypeOf(n)) {
				flag(ruleLiteral)
			}
		case *ast.CallExpr:
			if rule := s.callRule(n, info); rule != "" {
				flag(rule)
			}
		case *ast.ValueSpec:
			for _, name := range n.Names {
				if obj := info.Defs[name]; s.on(ruleVar) && obj != nil && holdsListSpec(obj.Type()) {
					flag(ruleVar)
				}
			}
		case *ast.StructType:
			for _, field := range n.Fields.List {
				if s.on(ruleField) && holdsListSpec(info.TypeOf(field.Type)) {
					flag(ruleField)
				}
			}
		case *ast.TypeSpec:
			if obj := info.Defs[n.Name]; obj != nil {
				if rule := s.typeRule(n, obj); rule != "" {
					flag(rule)
				}
			}
		case *ast.AssignStmt:
			if n.Tok != token.DEFINE && slices.ContainsFunc(n.Lhs, func(e ast.Expr) bool { return s.writesSpecField(e, info) }) {
				flag(ruleWrite)
			}
		case *ast.IncDecStmt:
			if s.writesSpecField(n.X, info) {
				flag(ruleWrite)
			}
		case *ast.UnaryExpr:
			if n.Op == token.AND && s.writesSpecField(n.X, info) {
				flag(ruleWrite) // a pointer to a spec's field writes it later
			}
		}
		return true
	})
}

// callRule names the rule a call breaks: new(spec), a conversion to a spec type, or a kernel builder.
func (s *listSpecScan) callRule(call *ast.CallExpr, info *types.Info) string {
	fun := info.Types[call.Fun]
	switch {
	case fun.IsType():
		if s.on(ruleConversion) && holdsListSpec(fun.Type) {
			return ruleConversion
		}
		return ""
	case fun.IsBuiltin():
		if id, ok := ast.Unparen(call.Fun).(*ast.Ident); ok && id.Name == "new" && len(call.Args) == 1 && s.on(ruleNew) && holdsListSpec(info.TypeOf(call.Args[0])) {
			return ruleNew
		}
		return ""
	}
	var id *ast.Ident
	switch f := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		id = f
	case *ast.SelectorExpr:
		id = f.Sel
	}
	if fn, ok := info.Uses[id].(*types.Func); ok && s.on(ruleBuilder) && fn.Pkg() != nil &&
		strings.HasPrefix(fn.Pkg().Path(), goModule+"internal/common/") && resultsHoldListSpec(fn) {
		return ruleBuilder
	}
	return ""
}

// typeRule names the rule a type declaration breaks: an alias of a spec type, or a defined type
// copying ListSpec's struct or holding specs underneath.
func (s *listSpecScan) typeRule(spec *ast.TypeSpec, obj types.Object) string {
	if spec.Assign.IsValid() {
		if s.on(ruleAlias) && holdsListSpec(obj.Type()) {
			return ruleAlias
		}
		return ""
	}
	if s.on(ruleTypeCopy) && (s.copiesListSpec(obj.Type()) || holdsListSpec(obj.Type().Underlying())) {
		return ruleTypeCopy
	}
	return ""
}

// writesSpecField reports a write target that is a field selected through a spec (or a part of one:
// an element of its slice, a field of its sort), so copy-and-mutate is caught and a read is not.
func (s *listSpecScan) writesSpecField(e ast.Expr, info *types.Info) bool {
	if !s.on(ruleWrite) {
		return false
	}
	for {
		switch x := ast.Unparen(e).(type) {
		case *ast.SelectorExpr:
			if sel := info.Selections[x]; sel != nil && sel.Kind() == types.FieldVal && holdsListSpec(sel.Recv()) {
				return true
			}
			e = x.X
		case *ast.IndexExpr:
			e = x.X
		case *ast.StarExpr:
			e = x.X
		default:
			return false
		}
	}
}

// checkListSpecsFile records the file's ListSpecs and reports each package-level var holding a spec,
// and each package-level function answering one, that ListSpecs does not reach through the file's
// declarations.
func (s *listSpecScan) checkListSpecsFile(f *ast.File, info *types.Info) {
	decls := map[types.Object]ast.Node{}
	type kept struct {
		name *ast.Ident
		rule string
	}
	var specs []kept
	var start types.Object
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			fn, ok := info.Defs[d.Name].(*types.Func)
			if !ok || d.Recv != nil {
				continue
			}
			decls[fn] = d
			switch {
			case d.Name.Name == "ListSpecs" && resultsHoldListSpec(fn):
				start = fn
				s.resolved[s.rel(f)] = true
			case resultsHoldListSpec(fn):
				specs = append(specs, kept{d.Name, ruleOrphanFunc})
			}
		case *ast.GenDecl:
			for _, vs := range valueSpecs(d) {
				for _, name := range vs.Names {
					if obj := info.Defs[name]; obj != nil {
						decls[obj] = vs // its own spec: a var reached does not reach its block's others
						if holdsListSpec(obj.Type()) {
							specs = append(specs, kept{name, ruleOrphanVar})
						}
					}
				}
			}
		}
	}
	reached := map[types.Object]bool{}
	for queue := []types.Object{start}; len(queue) > 0; queue = queue[1:] {
		obj := queue[0]
		if obj == nil || reached[obj] {
			continue
		}
		reached[obj] = true
		ast.Inspect(decls[obj], func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok {
				if used := info.Uses[id]; used != nil && decls[used] != nil {
					queue = append(queue, used)
				}
			}
			return true
		})
	}
	for _, k := range specs {
		if s.on(k.rule) && !reached[info.Defs[k.name]] {
			s.add(s.rel(f), k.name.Name+"-not-in-ListSpecs", "ListSpecs does not return this spec: it never reaches the registry")
		}
	}
}

// valueSpecs are the specs of a var declaration.
func valueSpecs(d *ast.GenDecl) []*ast.ValueSpec {
	if d.Tok != token.VAR {
		return nil
	}
	var out []*ast.ValueSpec
	for _, sp := range d.Specs {
		if vs, ok := sp.(*ast.ValueSpec); ok {
			out = append(out, vs)
		}
	}
	return out
}

// packageVars are the package-level var names of f.
func packageVars(f *ast.File) []*ast.Ident {
	var out []*ast.Ident
	for _, d := range f.Decls {
		if gd, ok := d.(*ast.GenDecl); ok {
			for _, vs := range valueSpecs(gd) {
				out = append(out, vs.Names...)
			}
		}
	}
	return out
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
