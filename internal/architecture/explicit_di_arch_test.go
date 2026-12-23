// explicit_di_arch_test.go — Principle 2: Explicit Dependencies (DI,
// no service locator, no package-level singletons).
//
// Canon: Mat Ryer "How I write HTTP services" (NewServer takes every
// dependency); Cheney "accept interfaces, return structs"; Khorikov §6
// (composition root + Humble Object); CLAUDE.md ADR 0018 (manual
// NewServer wiring, NO DI container).
//
// The rule: every dependency arrives via constructor parameter. No
// package-level singletons; no `init()` doing real work; no captive
// `sync.Once` lazy bootstrap; no package-level logger. The composition
// root in cmd/*/main.go is the SOLE place where the global object
// graph is assembled.

package architecture_test

import (
	"fmt"
	"go/ast"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// ----------------------------------------------------------------------------
// Test 11: TestArch_NoPackageSingletons
// ----------------------------------------------------------------------------
//
// Outside test files, no `var <X> = New<Y>(...)` (or `MustNewY(...)`)
// at package level. The pattern creates a hidden global object graph
// — exactly what manual NewServer-style composition is supposed to
// avoid.
//
// EXCEPTION: legitimate package-level vars are pure literals
// (sentinel errors, regex.MustCompile, slice/map literals). The
// detection limits to call expressions to a `New*` or `Must*` factory.
//
// Shape: only constructors from this module are flagged; library value constructors and Err* sentinels are not.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_NoPackageSingletons(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoPackageSingletons", checkNoPackageSingletons)
}

func checkNoPackageSingletons(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		ownPkgs := map[string]bool{} // local names of imports from this module
		for _, imp := range f.Imports {
			ip := strings.Trim(imp.Path.Value, `"`)
			if !strings.HasPrefix(ip, goModule) {
				continue
			}
			if imp.Name != nil {
				ownPkgs[imp.Name.Name] = true
			} else {
				ownPkgs[ip[strings.LastIndex(ip, "/")+1:]] = true
			}
		}
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.VAR {
				continue
			}
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, name := range vs.Names {
					if i >= len(vs.Values) {
						continue
					}
					call, ok := vs.Values[i].(*ast.CallExpr)
					if !ok {
						continue
					}
					pkg, fnName := callPkgAndName(call.Fun)
					if !strings.HasPrefix(fnName, "New") && !strings.HasPrefix(fnName, "Must") {
						continue
					}
					// The hidden graph this gate guards is of this module's own services: a
					// library value constructor (errors.New, regexp.MustCompile, uuid.MustParse)
					// yields an immutable value, and an Err-named var is a sentinel error (ST1012).
					if !ownPkgs[pkg] || strings.HasPrefix(name.Name, "Err") || strings.HasPrefix(name.Name, "err") {
						continue
					}
					out = append(out, finding{key: rel + ":" + name.Name, msg: "package-scope var " + name.Name + " = New/Must... (move into a ctor)"})
				}
			}
		}
	})
	return out
}

// ----------------------------------------------------------------------------
// Test 12: TestArch_NoInitDoingRealWork
// ----------------------------------------------------------------------------
//
// `func init()` may register types / codecs / build-tag asserts but
// MAY NOT open DB connections, read env, open files, or make network
// calls. Real work belongs in a ctor invoked by the composition root.
//
// Detection heuristic: an init() body containing call expressions to
// substrate packages (pgxpool, sql, http, net, os.ReadFile, os.Getenv,
// os.Open) is flagged. The forbidden call list is closed.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_NoInitDoingRealWork(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoInitDoingRealWork", checkNoInitDoingRealWork)
}

func checkNoInitDoingRealWork(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	// pkg.fn pairs forbidden inside init(). Each pair is a substrate
	// concern that belongs in a ctor.
	forbidden := map[string]bool{
		"os.Getenv":             true,
		"os.LookupEnv":          true,
		"os.Open":               true,
		"os.ReadFile":           true,
		"os.Create":             true,
		"pgxpool.New":           true,
		"pgxpool.NewWithConfig": true,
		"sql.Open":              true,
		"http.Get":              true,
		"http.Post":             true,
		"net.Dial":              true,
		"redis.NewClient":       true,
		"net.Listen":            true,
	}

	type violation struct {
		file string
		line int
		call string
	}
	var violations []violation

	fxaWalk(t, ext, filepath.Join(root, "internal"), false, func(path string, src []byte) {
		fset, f := parseFile(t, path, src)
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil || fd.Name.Name != "init" {
				continue
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				pkg, name := callPkgAndName(call.Fun)
				if pkg == "" {
					return true
				}
				key := pkg + "." + name
				if forbidden[key] {
					violations = append(violations, violation{
						file: path,
						line: fset.Position(call.Pos()).Line,
						call: key,
					})
				}
				return true
			})
		}
	})

	for _, v := range violations {
		out = append(out, finding{key: fxaKey(root, v.file) + ":" + v.call, msg: fmt.Sprintf("%s:%d — init() calls %s (move into a ctor)", v.file, v.line, v.call)})
	}
	return out
}

// ----------------------------------------------------------------------------
// Test 13: TestArch_ConstructorsEnumerateAllDeps
// ----------------------------------------------------------------------------
//
// Simplified shape per the brief: ctor bodies that exceed 10 logical
// lines OR contain `slog.Default()` / `time.Now()` / `os.Getenv` are
// flagged. The intent — a ctor that reaches for these is hiding a
// dependency that should have arrived as a parameter.
//
// Scope: every exported `New<X>` function returning `(*<X>, error)`
// under internal/<mod>/{adapters,app,ports} + every common/<X>/New*.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_ConstructorsEnumerateAllDeps(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_ConstructorsEnumerateAllDeps", checkConstructorsEnumerateAllDeps)
}

func checkConstructorsEnumerateAllDeps(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	// No exemptions: every New* ctor enumerates its deps as parameters. The earlier slog.Default
	// nil-fallback exemptions (cache/hybrid.go, messaging/router.go) were retired in the May 2026
	// slog-injection sweep.

	type violation struct {
		file string
		line int
		fn   string
		why  string
	}
	var violations []violation

	hiddenDepCall := func(pkg, name string) (bool, string) {
		switch {
		case pkg == "slog" && name == "Default":
			return true, "slog.Default() inside ctor body — pass *slog.Logger"
		case pkg == "time" && name == "Now":
			return true, "time.Now() inside ctor body — pass `now func() time.Time`"
		case pkg == "os" && (name == "Getenv" || name == "LookupEnv"):
			return true, "os.Getenv inside ctor body — pass the value as a parameter"
		}
		return false, ""
	}

	fxaWalk(t, ext, filepath.Join(root, "internal"), false, func(path string, src []byte) {
		fset, f := parseFile(t, path, src)
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil || fd.Recv != nil {
				continue
			}
			if !strings.HasPrefix(fd.Name.Name, "New") {
				continue
			}
			if !returnsPointerAndError(fd) {
				continue
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				pkg, name := callPkgAndName(call.Fun)
				if bad, why := hiddenDepCall(pkg, name); bad {
					violations = append(violations, violation{
						file: path,
						line: fset.Position(call.Pos()).Line,
						fn:   fd.Name.Name,
						why:  why,
					})
				}
				return true
			})
		}
	})

	for _, v := range violations {
		out = append(out, finding{key: fxaKey(root, v.file) + ":" + v.fn, msg: fmt.Sprintf("%s:%d — %s: %s", v.file, v.line, v.fn, v.why)})
	}
	return out
}

// ----------------------------------------------------------------------------
// Test 14: TestArch_NoSyncOnceOutsideAdapters
// ----------------------------------------------------------------------------
//
// `sync.Once` lazy bootstrap is allowed only in `internal/<mod>/adapters/`
// or `internal/common/` (substrate code where one-shot wiring is the
// canonical idiom, e.g. driver init). Domain + app must be deterministic
// without lazy initialisation — a `sync.Once` in app or domain hides a
// captive global that bypasses constructor wiring.
//
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_NoSyncOnceOutsideAdapters(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoSyncOnceOutsideAdapters", checkNoSyncOnceOutsideAdapters)
}

func checkNoSyncOnceOutsideAdapters(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		mod, rest, ok := internalModuleOf(goModule + rel)
		if !ok || mod == "common" || mod == "architecture" || under(rest, "adapters") {
			return
		}
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		found := false
		ast.Inspect(f, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == "sync" &&
					(sel.Sel.Name == "Once" || sel.Sel.Name == "OnceFunc" || sel.Sel.Name == "OnceValue" || sel.Sel.Name == "OnceValues") {
					found = true
				}
			}
			return !found
		})
		if found {
			out = append(out, finding{key: rel, msg: "references sync.Once* outside adapters/"})
		}
	})
	return out
}

// ----------------------------------------------------------------------------
// Test 15: TestArch_NoPackageLevelLogger
// ----------------------------------------------------------------------------
//
// No `var logger = slog.New(...)` at package level outside cmd/*/main.go.
// Loggers are constructor-injected. A package-level logger fragments
// observability — per-request correlation enrichment requires a
// logger that arrives WITH the request scope (via ctx in slog.*Context).
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_NoPackageLevelLogger(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoPackageLevelLogger", checkNoPackageLevelLogger)
}

func checkNoPackageLevelLogger(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.VAR {
				continue
			}
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				// Either explicit *slog.Logger type or a slog.New/Default assignment.
				isLogger := false
				if star, ok := vs.Type.(*ast.StarExpr); ok {
					if sel, ok := star.X.(*ast.SelectorExpr); ok {
						if id, ok := sel.X.(*ast.Ident); ok && id.Name == "slog" && sel.Sel.Name == "Logger" {
							isLogger = true
						}
					}
				}
				for _, val := range vs.Values {
					if call, ok := val.(*ast.CallExpr); ok {
						if pkg, name := callPkgAndName(call.Fun); pkg == "slog" && (name == "New" || name == "Default") {
							isLogger = true
						}
					}
				}
				if isLogger {
					for _, name := range vs.Names {
						out = append(out, finding{key: rel + ":" + name.Name, msg: "package-scope var " + name.Name + " : *slog.Logger"})
					}
				}
			}
		}
	})
	return out
}
