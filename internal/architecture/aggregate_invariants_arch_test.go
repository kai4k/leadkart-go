// aggregate_invariants_arch_test.go — Principle 3: Aggregate Invariant
// Discipline.
//
// Per Vernon IDDD ch. 4 + ch. 8, Khorikov §11, Wild Workouts canon:
// the aggregate root is the only consistency boundary; all state
// changes flow through the factory/method API; events form a sealed
// closed set; rehydration is silent (does NOT re-validate or re-emit).
//
// Tests in this file:
//   16. TestArch_AggregatesHaveFactoryAndUnmarshal
//   17. TestArch_DomainEventsSealed
//   18. TestArch_AggregatesNoPublicFields
//   19. TestArch_ConstructionOnlyViaFactory
//   20. TestArch_MutatorsEmitEventsOnStateChange
//   21. TestArch_UnmarshalFromDBDoesNotEmitEvents
//   22. TestArch_UnmarshalFromDBDoesNotValidate
//   23. TestArch_AggregateIDsUseTypedIDs

package architecture_test

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// domainAggregate is a domain package that declares `type Repository interface`.
// Its roots are read from that interface: every struct of the package that a
// method takes by pointer, directly or through a callback, is one the
// repository writes. No root is guessed from the package's name.
type domainAggregate struct {
	dir   string // internal/<module>/domain/<package>
	roots map[string]bool
	files map[string]*ast.File // rel path -> parsed source
	fset  map[string]*token.FileSet
}

func domainAggregates(t *testing.T, root, ext string) []domainAggregate {
	t.Helper()
	byDir := map[string]*domainAggregate{}
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		if mod, rest, ok := internalModuleOf(goModule + rel); !ok || mod == "common" || mod == "architecture" || !under(rest, "domain") {
			return
		}
		fset, f := parseFile(t, rel, src)
		dir := path.Dir(rel)
		a := byDir[dir]
		if a == nil {
			a = &domainAggregate{dir: dir, files: map[string]*ast.File{}, fset: map[string]*token.FileSet{}}
			byDir[dir] = a
		}
		a.files[rel], a.fset[rel] = f, fset
	})
	roots := aggregateRoots(t, root, ext)
	var out []domainAggregate
	for _, dir := range slices.Sorted(maps.Keys(byDir)) {
		a := byDir[dir]
		if found, ok := roots[dir]; ok {
			a.roots = found
			out = append(out, *a)
		}
	}
	return out
}

// aggregateRoots types every domain package and returns, per package directory,
// its aggregate roots. A port is an interface with a method taking a context,
// whatever it is called, embedded methods included. A struct of the package is a
// root when a port takes it by pointer (also inside a slice or an update func),
// or when it guards state (has an unexported field) and a port both takes and
// returns it by value. A package is listed when it has a root or declares a
// Repository, so a Repository that names none still fails the factory gate.
func aggregateRoots(t *testing.T, root, ext string) map[string]map[string]bool {
	t.Helper()
	out := map[string]map[string]bool{}
	inDomain := func(dir string) bool { return strings.Contains(dir+"/", "/domain/") }
	for _, p := range typedPackages(t, root, ext, inDomain) {
		if len(p.GoFiles) == 0 {
			continue
		}
		dir := fxaKey(root, filepath.Dir(p.GoFiles[0]))
		byPointer, taken, returned := map[string]bool{}, map[string]bool{}, map[string]bool{}
		// guarded collects structs with unexported state; byPointer is nil for results.
		var walk func(x types.Type, guarded, byPointer map[string]bool, pointed bool)
		walk = func(x types.Type, guarded, byPointer map[string]bool, pointed bool) {
			switch x := x.(type) {
			case *types.Pointer:
				walk(x.Elem(), guarded, byPointer, true)
			case *types.Slice:
				walk(x.Elem(), guarded, byPointer, pointed)
			case *types.Map:
				walk(x.Key(), guarded, byPointer, pointed)
				walk(x.Elem(), guarded, byPointer, pointed)
			case *types.Signature:
				for i := range x.Params().Len() {
					walk(x.Params().At(i).Type(), guarded, byPointer, pointed)
				}
			case *types.Named:
				st, ok := x.Underlying().(*types.Struct)
				if !ok || x.Obj().Pkg() != p.Types {
					return
				}
				if pointed && byPointer != nil {
					byPointer[x.Obj().Name()] = true
				}
				for i := range st.NumFields() {
					if !st.Field(i).Exported() {
						guarded[x.Obj().Name()] = true
					}
				}
			}
		}
		repository := false
		for _, name := range p.Types.Scope().Names() {
			iface, ok := p.Types.Scope().Lookup(name).Type().Underlying().(*types.Interface)
			if !ok {
				continue
			}
			repository = repository || name == "Repository"
			for i := range iface.NumMethods() {
				sig := iface.Method(i).Signature()
				if sig.Params().Len() == 0 || sig.Params().At(0).Type().String() != "context.Context" {
					continue
				}
				walk(sig, taken, byPointer, false)
				for j := range sig.Results().Len() {
					walk(sig.Results().At(j).Type(), returned, nil, false)
				}
			}
		}
		for name := range taken {
			if returned[name] {
				byPointer[name] = true
			}
		}
		if repository || len(byPointer) > 0 {
			out[dir] = byPointer
		}
	}
	return out
}

// ----------------------------------------------------------------------------
// Test 16: TestArch_AggregatesHaveFactoryAndUnmarshal
// ----------------------------------------------------------------------------
//
// Every aggregate package MUST expose both a `New(...) (*<Agg>, error)`
// factory (enforces invariants on creation) AND an
// `Unmarshal*FromDB(snapshot) *<Agg>` re-hydration (repository-only,
// does NOT re-validate).
//
// AGGREGATE DETECTION: see domainAggregates. A Repository that names no root
// fails here, so no aggregate can slip past the other gates.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_AggregatesHaveFactoryAndUnmarshal(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_AggregatesHaveFactoryAndUnmarshal", checkAggregatesHaveFactoryAndUnmarshal)
}

func checkAggregatesHaveFactoryAndUnmarshal(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	for _, a := range domainAggregates(t, root, ext) {
		hasFactory, hasUnmarshal := false, false
		for _, f := range a.files {
			for _, decl := range f.Decls {
				fd, ok := decl.(*ast.FuncDecl)
				if !ok || fd.Recv != nil {
					continue
				}
				name := fd.Name.Name
				if strings.HasPrefix(name, "New") && returnsRootAndError(fd, a.roots) {
					hasFactory = true
				}
				if strings.HasPrefix(name, "Unmarshal") && strings.HasSuffix(name, "FromDB") {
					hasUnmarshal = true
				}
			}
		}
		var missing []string
		if len(a.roots) == 0 {
			missing = append(missing, "a port method that takes the aggregate root")
		}
		if !hasFactory {
			missing = append(missing, "New<Agg>(...) factory returning a root and an error")
		}
		if !hasUnmarshal {
			missing = append(missing, "Unmarshal[<Type>]FromDB re-hydration")
		}
		if len(missing) > 0 {
			out = append(out, finding{key: a.dir, msg: fmt.Sprintf("%s — missing: %v", a.dir, missing)})
		}
	}
	return out
}

// ----------------------------------------------------------------------------
// Test 17: TestArch_DomainEventsSealed
// ----------------------------------------------------------------------------
//
// Every domain Event interface uses the SEALED marker pattern. Per
// Vernon IDDD ch. 8 + Wild Workouts canon: domain events form a closed
// set per aggregate; an external package adding its own type to the
// marker interface would be a domain-modelling escape hatch. The seal
// is an unexported method (e.g. `isTenantEvent()`) — only types in the
// same package can implement it.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_DomainEventsSealed(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_DomainEventsSealed", checkDomainEventsSealed)
}

func checkDomainEventsSealed(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	type violation struct {
		file   string
		typ    string
		reason string
	}
	var violations []violation

	for _, mod := range fxaModules(root) {
		domainDir := filepath.Join(filepath.Join(root, "internal"), mod, "domain")
		fxaWalk(t, ext, domainDir, false, func(path string, src []byte) {
			_, f := parseFile(t, path, src)
			ast.Inspect(f, func(n ast.Node) bool {
				ts, ok := n.(*ast.TypeSpec)
				if !ok {
					return true
				}
				if ts.Name.Name != "Event" {
					return true
				}
				iface, ok := ts.Type.(*ast.InterfaceType)
				if !ok {
					return true
				}
				if iface.Methods == nil || len(iface.Methods.List) == 0 {
					violations = append(violations, violation{
						file:   path,
						typ:    ts.Name.Name,
						reason: "Event interface has no seal method",
					})
					return true
				}
				sealed := false
				for _, m := range iface.Methods.List {
					for _, name := range m.Names {
						if strings.HasPrefix(name.Name, "is") && !ast.IsExported(name.Name) {
							sealed = true
						}
					}
				}
				if !sealed {
					violations = append(violations, violation{
						file:   path,
						typ:    ts.Name.Name,
						reason: "Event interface lacks an unexported seal method",
					})
				}
				return true
			})
		})
	}

	for _, v := range violations {
		out = append(out, finding{key: fxaKey(root, v.file) + ":" + v.typ, msg: fmt.Sprintf("%s — type %s: %s", v.file, v.typ, v.reason)})
	}
	return out
}

// ----------------------------------------------------------------------------
// Test 18: TestArch_AggregatesNoPublicFields
// ----------------------------------------------------------------------------
//
// Every aggregate root struct has all fields unexported. External
// access via methods only. Per Vernon IDDD ch. 5: invariants are
// enforced by the aggregate; exposing a field bypasses that.
//
// AGGREGATE DETECTION: see domainAggregates.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_AggregatesNoPublicFields(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_AggregatesNoPublicFields", checkAggregatesNoPublicFields)
}

func checkAggregatesNoPublicFields(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	forEachRootStruct(t, root, ext, func(rel string, fset *token.FileSet, name string, st *ast.StructType) {
		for _, field := range st.Fields.List {
			for _, fn := range fieldNames(field) {
				if ast.IsExported(fn) {
					out = append(out, finding{key: rel + ":" + name + "." + fn, msg: fmt.Sprintf("%s:%d — %s has exported field %s (must be unexported)", rel, fset.Position(field.Pos()).Line, name, fn)})
				}
			}
		}
	})
	return out
}

// fieldNames lists a struct field's names; an embedded field is named by its type.
func fieldNames(field *ast.Field) []string {
	if len(field.Names) == 0 {
		t := field.Type
		if star, ok := t.(*ast.StarExpr); ok {
			t = star.X
		}
		if sel, ok := t.(*ast.SelectorExpr); ok {
			return []string{sel.Sel.Name}
		}
		if id, ok := t.(*ast.Ident); ok {
			return []string{id.Name}
		}
		return nil
	}
	names := make([]string, len(field.Names))
	for i, n := range field.Names {
		names[i] = n.Name
	}
	return names
}

// forEachRootStruct calls fn for the declaration of every aggregate root.
func forEachRootStruct(t *testing.T, root, ext string, fn func(rel string, fset *token.FileSet, name string, st *ast.StructType)) {
	t.Helper()
	for _, a := range domainAggregates(t, root, ext) {
		for rel, f := range a.files {
			ast.Inspect(f, func(n ast.Node) bool {
				if ts, ok := n.(*ast.TypeSpec); ok && a.roots[ts.Name.Name] {
					if st, ok := ts.Type.(*ast.StructType); ok {
						fn(rel, a.fset[rel], ts.Name.Name, st)
					}
				}
				return true
			})
		}
	}
}

// ----------------------------------------------------------------------------
// Test 19: TestArch_ConstructionOnlyViaFactory
// ----------------------------------------------------------------------------
//
// Outside the aggregate's own package, no composite literal
// `<aggPkg>.<Root>{...}` outside test files. Forces `New<X>` or
// `Unmarshal<X>FromDB` usage.
//
// The literal's package is resolved through the file's imports, so two modules
// with a package of the same name (orders and purchase `payment`) stay apart.
// The empty literal returned beside an error is the zero value, not an aggregate.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_ConstructionOnlyViaFactory(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_ConstructionOnlyViaFactory", checkConstructionOnlyViaFactory)
}

func checkConstructionOnlyViaFactory(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	roots := map[string]map[string]bool{} // import path -> roots
	for _, a := range domainAggregates(t, root, ext) {
		roots[goModule+a.dir] = a.roots
	}
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		fset, f := parseFile(t, rel, src)
		imports := map[string]string{} // local name -> import path
		for _, imp := range f.Imports {
			p := strings.Trim(imp.Path.Value, `"`)
			name := path.Base(p)
			if imp.Name != nil {
				name = imp.Name.Name
			}
			imports[name] = p
		}
		zero := map[ast.Expr]bool{} // T{} in `return T{}, err`
		ast.Inspect(f, func(n ast.Node) bool {
			if ret, ok := n.(*ast.ReturnStmt); ok && len(ret.Results) > 1 {
				if last, ok := ret.Results[len(ret.Results)-1].(*ast.Ident); !ok || last.Name != "nil" {
					for _, r := range ret.Results {
						if cl, ok := r.(*ast.CompositeLit); ok && len(cl.Elts) == 0 {
							zero[cl] = true
						}
					}
				}
			}
			cl, ok := n.(*ast.CompositeLit)
			if !ok || zero[cl] {
				return true
			}
			sel, ok := cl.Type.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if id, ok := sel.X.(*ast.Ident); ok && roots[imports[id.Name]][sel.Sel.Name] {
				expr := id.Name + "." + sel.Sel.Name + "{...}"
				out = append(out, finding{key: rel + ":" + expr, msg: fmt.Sprintf("%s:%d — %s outside the aggregate's own package", rel, fset.Position(cl.Pos()).Line, expr)})
			}
			return true
		})
	})
	return out
}

// ----------------------------------------------------------------------------
// Test 20: TestArch_MutatorsEmitEventsOnStateChange
// ----------------------------------------------------------------------------
//
// Heuristic: methods on the aggregate root that return an error (likely
// state mutators) should EITHER call `recordEvent` somewhere in their
// body, OR have a body of < 10 LOC (likely a pure guard / getter).
//
// This catches the "silent state change" bug — a mutation that updates
// fields without enqueuing the corresponding domain event.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_MutatorsEmitEventsOnStateChange(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_MutatorsEmitEventsOnStateChange", checkMutatorsEmitEventsOnStateChange)
}

func checkMutatorsEmitEventsOnStateChange(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	type violation struct {
		file string
		line int
		fn   string
		typ  string
	}
	var violations []violation

	for _, mod := range fxaModules(root) {
		domainDir := filepath.Join(filepath.Join(root, "internal"), mod, "domain")
		fxaWalk(t, ext, domainDir, false, func(path string, src []byte) {
			fset, f := parseFile(t, path, src)
			pkgName := f.Name.Name
			expected := strings.ToUpper(pkgName[:1]) + pkgName[1:]
			for _, decl := range f.Decls {
				fd, ok := decl.(*ast.FuncDecl)
				if !ok || fd.Recv == nil || fd.Body == nil {
					continue
				}
				// Receiver must be the aggregate root type.
				rt := fd.Recv.List[0].Type
				if star, ok := rt.(*ast.StarExpr); ok {
					rt = star.X
				}
				id, ok := rt.(*ast.Ident)
				if !ok || id.Name != expected {
					continue
				}
				// Return list must include error.
				if fd.Type.Results == nil {
					continue
				}
				hasErr := false
				for _, r := range fd.Type.Results.List {
					if rid, ok := r.Type.(*ast.Ident); ok && rid.Name == "error" {
						hasErr = true
						break
					}
				}
				if !hasErr {
					continue
				}
				// Count LOC (rough — last - first line).
				start := fset.Position(fd.Body.Lbrace).Line
				end := fset.Position(fd.Body.Rbrace).Line
				loc := end - start
				if loc < 10 {
					continue
				}
				// Search body for `recordEvent` call.
				emits := false
				ast.Inspect(fd.Body, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					if callName(call.Fun) == "recordEvent" {
						emits = true
						return false
					}
					return true
				})
				if !emits {
					violations = append(violations, violation{
						file: path,
						line: fset.Position(fd.Pos()).Line,
						fn:   fd.Name.Name,
						typ:  expected,
					})
				}
			}
		})
	}

	for _, v := range violations {
		out = append(out, finding{key: fxaKey(root, v.file) + ":" + v.typ + "." + v.fn, msg: fmt.Sprintf("%s:%d — %s.%s returns error + >10 LOC but never calls recordEvent", v.file, v.line, v.typ, v.fn)})
	}
	return out
}

// ----------------------------------------------------------------------------
// Test 21: TestArch_UnmarshalFromDBDoesNotEmitEvents
// ----------------------------------------------------------------------------
//
// `Unmarshal*FromDB` bodies must NOT call `recordEvent`. Rehydration
// reconstructs already-validated, already-emitted state — emitting an
// event during rehydration would re-publish historical events on every
// repository read.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_UnmarshalFromDBDoesNotEmitEvents(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_UnmarshalFromDBDoesNotEmitEvents", checkUnmarshalFromDBDoesNotEmitEvents)
}

func checkUnmarshalFromDBDoesNotEmitEvents(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		if mod, rest, ok := internalModuleOf(goModule + rel); !ok || mod == "common" || mod == "architecture" || !under(rest, "domain") {
			return
		}
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			name := fd.Name.Name
			if !strings.HasPrefix(name, "Unmarshal") || !strings.HasSuffix(name, "FromDB") {
				continue
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok && callName(call.Fun) == "recordEvent" {
					out = append(out, finding{key: rel + ":" + name, msg: name + " calls recordEvent during rehydration; events come only from factories and mutators"})
				}
				return true
			})
		}
	})
	return out
}

// ----------------------------------------------------------------------------
// Test 22: TestArch_UnmarshalFromDBDoesNotValidate
// ----------------------------------------------------------------------------
//
// `Unmarshal*FromDB` bodies must NOT call any function named
// `validate*`. Rehydration trusts the DB — the row was validated on
// insert; re-validating on every read costs CPU + risks rejecting
// historical rows that were valid at write-time but fail a tightened
// rule today.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_UnmarshalFromDBDoesNotValidate(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_UnmarshalFromDBDoesNotValidate", checkUnmarshalFromDBDoesNotValidate)
}

func checkUnmarshalFromDBDoesNotValidate(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		if mod, rest, ok := internalModuleOf(goModule + rel); !ok || mod == "common" || mod == "architecture" || !under(rest, "domain") {
			return
		}
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			name := fd.Name.Name
			if !strings.HasPrefix(name, "Unmarshal") || !strings.HasSuffix(name, "FromDB") {
				continue
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if cn := callName(call.Fun); strings.HasPrefix(cn, "validate") || strings.HasPrefix(cn, "Validate") {
					out = append(out, finding{key: rel + ":" + name, msg: name + " calls " + cn + "() during rehydration; the DB is trusted, validation happens at write time"})
				}
				return true
			})
		}
	})
	return out
}

// ----------------------------------------------------------------------------
// Test 23: TestArch_AggregateIDsUseTypedIDs
// ----------------------------------------------------------------------------
//
// Aggregate root structs' `id` field type is a named type ending in
// `ID` (e.g. `tenant.ID`), not raw `string` or `uuid.UUID`. Per Wild
// Workouts: typed IDs prevent accidental swap (TenantID vs UserID)
// + give the codebase a single place to evolve the underlying repr
// (UUID v4 -> v7 was a one-file change).
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_AggregateIDsUseTypedIDs(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_AggregateIDsUseTypedIDs", checkAggregateIDsUseTypedIDs)
}

func checkAggregateIDsUseTypedIDs(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	forEachRootStruct(t, root, ext, func(rel string, fset *token.FileSet, name string, st *ast.StructType) {
		for _, field := range st.Fields.List {
			for _, fn := range field.Names {
				if fn.Name != "id" && fn.Name != "ID" {
					continue
				}
				// Acceptable types: Ident `ID` (in-package), or
				// SelectorExpr `<pkg>.ID`.
				typed := false
				switch tt := field.Type.(type) {
				case *ast.Ident:
					typed = strings.HasSuffix(tt.Name, "ID")
				case *ast.SelectorExpr:
					typed = strings.HasSuffix(tt.Sel.Name, "ID")
				}
				if !typed {
					out = append(out, finding{key: rel + ":" + name, msg: fmt.Sprintf("%s:%d — %s.id is not a typed ID (use named type ending in `ID`)", rel, fset.Position(field.Pos()).Line, name)})
				}
			}
		}
	})
	return out
}
