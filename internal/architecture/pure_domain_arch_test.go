// pure_domain_arch_test.go — Principle 1: Pure Domain.
//
// The domain layer has no hidden inputs and no hidden outputs. Time,
// randomness, identifiers, environment, filesystem, concurrency, and
// loggers are all dependencies — they enter the domain via method
// parameters or constructor-injected closures, NEVER via package-level
// globals or substrate-package calls.
//
// Canon: Khorikov "Unit Testing Principles" §4 + §11 (side-effect-free
// domain, mocking time); Vernon IDDD ch. 4 (Aggregates); TDL Wild
// Workouts (the canonical Go DDD reference); Hennessy & Sicheri,
// "Designing Data-Intensive Applications" §2 (the "pure function"
// boundary).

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
// Test 1: TestArch_NoClockPackageReference
// ----------------------------------------------------------------------------
//
// Per the May 2026 clock-injection refactor (commit a33e9a0): the
// previous `internal/common/clock` package is DELETED. Aggregates take
// `now time.Time` as an explicit parameter at the end of their method
// signatures. Handlers carry a `now func() time.Time` constructor
// dependency; composition root wires `time.Now`, tests inject a fixed
// closure. Any future re-introduction of a clock package or a
// `clock.Now()` call trips a PR-time failure.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_NoClockPackageReference(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoClockPackageReference", checkNoClockPackageReference)
}

func checkNoClockPackageReference(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	tokens := []string{"clock.Now", "clock.Set", "clock.Reset", "freezeClock", "activeFreezes"}

	type violation struct {
		file  string
		token string
		line  int
	}
	var violations []violation

	fxaWalk(t, ext, filepath.Join(root, "internal"), false, func(path string, src []byte) {
		stripped := stripGoComments(string(src))
		for _, tok := range tokens {
			idx := 0
			for {
				j := strings.Index(stripped[idx:], tok)
				if j < 0 {
					break
				}
				absolute := idx + j
				line := 1 + strings.Count(stripped[:absolute], "\n")
				violations = append(violations, violation{file: path, token: tok, line: line})
				idx = absolute + len(tok)
			}
		}
	})

	for _, v := range violations {
		out = append(out, finding{key: fxaKey(root, v.file), msg: fmt.Sprintf("%s", v.file)})
	}
	return out
}

// ----------------------------------------------------------------------------
// Test 2: TestArch_NoTimeNowInDomain
// ----------------------------------------------------------------------------
//
// Domain layer is time-pure. Per Khorikov §11 + Wild Workouts + Vernon
// IDDD: time flows in via method parameters (`now time.Time` last arg).
// A direct `time.Now()` call in the domain makes the aggregate
// non-deterministic + un-testable without monkey-patching.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_NoTimeNowInDomain(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoTimeNowInDomain", checkNoTimeNowInDomain)
}

func checkNoTimeNowInDomain(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	walkModuleSub(t, root, ext, "domain", func(rel string, src []byte) {
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			pkg, name := callPkgAndName(call.Fun)
			if pkg == "time" && name == "Now" {
				out = append(out, finding{key: rel + ":" + "time.Now", msg: "time.Now() inside domain (take now time.Time as a parameter)"})
			}
			return true
		})
	})
	return out
}

// ----------------------------------------------------------------------------
// Test 3: TestArch_HandlersInjectNow
// ----------------------------------------------------------------------------
//
// Every *Handler method in app/command/ or app/query/ that needs
// wall-clock time MUST acquire it from an injected
// `now func() time.Time` field, NOT by calling `time.Now()` directly.
// The composition root wires `time.Now` into every handler ctor; tests
// inject a fixed-time closure for determinism.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_HandlersInjectNow(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_HandlersInjectNow", checkHandlersInjectNow)
}

func checkHandlersInjectNow(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	type violation struct {
		file string
		line int
		fn   string
	}
	var violations []violation

	for _, mod := range fxaModules(root) {
		for _, sub := range []string{"command", "query"} {
			dir := filepath.Join(filepath.Join(root, "internal"), mod, "app", sub)
			fxaWalk(t, ext, dir, false, func(path string, src []byte) {
				fset, f := parseFile(t, path, src)
				for _, decl := range f.Decls {
					fd, ok := decl.(*ast.FuncDecl)
					if !ok || fd.Recv == nil || fd.Body == nil {
						continue
					}
					if !isHandlerReceiver(fd.Recv) {
						continue
					}
					ast.Inspect(fd.Body, func(n ast.Node) bool {
						call, ok := n.(*ast.CallExpr)
						if !ok {
							return true
						}
						pkg, name := callPkgAndName(call.Fun)
						if pkg == "time" && name == "Now" {
							violations = append(violations, violation{
								file: path,
								line: fset.Position(call.Pos()).Line,
								fn:   fd.Name.Name,
							})
						}
						return true
					})
				}
			})
		}
	}

	for _, v := range violations {
		out = append(out, finding{key: fxaKey(root, v.file), msg: fmt.Sprintf("%s:%d", v.file, v.line)})
	}
	return out
}

// ----------------------------------------------------------------------------
// Test 4: TestArch_NoRandInDomain
// ----------------------------------------------------------------------------
//
// Random is a hidden input. Domain methods that need entropy take an
// `io.Reader` parameter or accept caller-supplied values. Importing
// crypto/rand or math/rand directly in the domain breaks determinism
// and forces test code into monkey-patching gymnastics.
//
// Canon: Khorikov §11 (mocking time generalises to all environmental
// inputs); Wild Workouts repository pattern (callers own the random
// source).
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_NoRandInDomain(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoRandInDomain", checkNoRandInDomain)
}

func checkNoRandInDomain(t *testing.T, root, ext string) []finding {
	t.Helper()
	forbidden := map[string]bool{
		"crypto/rand":  true,
		"math/rand":    true,
		"math/rand/v2": true,
	}
	var out []finding
	walkModuleSub(t, root, ext, "domain", func(rel string, src []byte) {
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		for _, imp := range f.Imports {
			if p := strings.Trim(imp.Path.Value, `"`); forbidden[p] {
				out = append(out, finding{key: rel + ":" + p, msg: "domain imports " + p + " (random is a hidden input)"})
			}
		}
	})
	return out
}

// ----------------------------------------------------------------------------
// Test 5: TestArch_NoUUIDGenerationInDomain
// ----------------------------------------------------------------------------
//
// IDs are caller-supplied. Aggregates take `id <Type>ID` as a
// constructor parameter; the calling handler owns the factory
// (typically wired from `ids.NewV7` in the composition root). Calling
// `ids.NewV7`, `uuid.New*`, or `uuid.NewV7` inside domain code makes
// the aggregate non-deterministic across replays and prevents
// idempotency-keyed retries from reproducing the same row.
//
// Canon: Vernon IDDD ch. 5 (Entities — identity given at creation);
// Wild Workouts (every ctor takes `id X.ID`).
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_NoUUIDGenerationInDomain(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoUUIDGenerationInDomain", checkNoUUIDGenerationInDomain)
}

func checkNoUUIDGenerationInDomain(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	walkModuleSub(t, root, ext, "domain", func(rel string, src []byte) {
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			pkg, name := callPkgAndName(call.Fun)
			if (pkg == "ids" || pkg == "uuid") && strings.HasPrefix(name, "New") {
				out = append(out, finding{key: rel + ":" + pkg + "." + name, msg: pkg + "." + name + "() called from domain"})
			}
			return true
		})
	})
	return out
}

// ----------------------------------------------------------------------------
// Test 6: TestArch_NoOsGetenvOutsideConfigAndMain
// ----------------------------------------------------------------------------
//
// `os.Getenv` / `os.LookupEnv` are allowed ONLY in:
//   - cmd/*/main.go (composition root reads env into AppConfig)
//   - internal/common/config/ (koanf-backed config loader)
//   - scripts/devenv/* (dev-environment helpers)
//   - test files
//
// Domain/app/ports/adapters never reach into env directly — config
// arrives through constructor parameters. Anything else is a hidden
// input that nullifies determinism + makes the affected code untestable
// without env-var fixtures.
//
// Canon: 12-factor app §III (config in env, READ at startup); ADR 0017
// (koanf); Brandur "12-factor without the cult" (config is data, not
// behaviour).
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_NoOsGetenvOutsideConfigAndMain(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoOsGetenvOutsideConfigAndMain", checkNoOsGetenvOutsideConfigAndMain)
}

func checkNoOsGetenvOutsideConfigAndMain(t *testing.T, root, ext string) []finding {
	t.Helper()
	allowedPathSubstrings := []string{
		"/internal/common/config/",
		"/cmd/", // catches cmd/api/main.go + cmd/worker/main.go etc.
		"/scripts/devenv/",
	}
	isAllowed := func(slashPath string) bool {
		for _, sub := range allowedPathSubstrings {
			if strings.Contains(slashPath, sub) {
				return true
			}
		}
		return false
	}

	var out []finding
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		if isAllowed("/" + rel) {
			return
		}
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			pkg, name := callPkgAndName(call.Fun)
			if pkg == "os" && (name == "Getenv" || name == "LookupEnv") {
				out = append(out, finding{key: rel + ":" + name, msg: "os." + name + " outside config/ and cmd/ (config arrives through constructors)"})
			}
			return true
		})
	})
	return out
}

// ----------------------------------------------------------------------------
// Test 7: TestArch_NoFilesystemInDomain
// ----------------------------------------------------------------------------
//
// The domain cannot touch the filesystem. Filesystem I/O is a substrate
// concern — it belongs in adapters. Importing `os`, `io/ioutil`, or
// `path/filepath` for I/O inside the domain makes the aggregate's
// behaviour depend on disk state that no test fixture can isolate.
//
// EXCEPTION: `path` (pure-string operations on slash-separated paths)
// is permitted — it does no I/O.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_NoFilesystemInDomain(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoFilesystemInDomain", checkNoFilesystemInDomain)
}

func checkNoFilesystemInDomain(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	forbidden := map[string]bool{
		"os":            true,
		"io/ioutil":     true,
		"path/filepath": true,
	}

	type violation struct {
		file string
		imp  string
	}
	var violations []violation

	for _, mod := range fxaModules(root) {
		domainDir := filepath.Join(filepath.Join(root, "internal"), mod, "domain")
		fxaWalk(t, ext, domainDir, false, func(path string, src []byte) {
			for _, imp := range parseImports(t, path, src) {
				if forbidden[imp] {
					violations = append(violations, violation{file: path, imp: imp})
				}
			}
		})
	}

	for _, v := range violations {
		out = append(out, finding{key: fxaKey(root, v.file), msg: fmt.Sprintf("%s", v.file)})
	}
	return out
}

// ----------------------------------------------------------------------------
// Test 8: TestArch_NoGoroutinesInDomain
// ----------------------------------------------------------------------------
//
// The domain cannot spawn goroutines or coordinate via channels /
// mutexes. Concurrency is a runtime concern — the domain models the
// business in single-threaded values; cross-aggregate coordination
// happens via integration events, never via in-process goroutines.
//
// Detected: `go <expr>` statements (token.GO); channel type literals
// (`chan T`); imports of sync's mutex/waitgroup primitives.
//
// Canon: Bryan Mills "Rethinking Concurrency Patterns" (GopherCon 2018
// — keep concurrency at the edges); Vernon IDDD ch. 10 (aggregates
// own a single consistency boundary, single-threaded).
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_NoGoroutinesInDomain(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoGoroutinesInDomain", checkNoGoroutinesInDomain)
}

func checkNoGoroutinesInDomain(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	type violation struct {
		file string
		line int
		kind string
	}
	var violations []violation

	for _, mod := range fxaModules(root) {
		domainDir := filepath.Join(filepath.Join(root, "internal"), mod, "domain")
		fxaWalk(t, ext, domainDir, false, func(path string, src []byte) {
			imports := parseImports(t, path, src)
			for _, imp := range imports {
				if imp == "sync" {
					violations = append(violations, violation{file: path, kind: "imports sync"})
				}
			}
			fset, f := parseFile(t, path, src)
			ast.Inspect(f, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.GoStmt:
					violations = append(violations, violation{
						file: path,
						line: fset.Position(x.Pos()).Line,
						kind: "go statement",
					})
				case *ast.ChanType:
					violations = append(violations, violation{
						file: path,
						line: fset.Position(x.Pos()).Line,
						kind: "chan type",
					})
				}
				return true
			})
		})
	}

	for _, v := range violations {
		out = append(out, finding{key: fxaKey(root, v.file), msg: fmt.Sprintf("%s:%d", v.file, v.line)})
	}
	return out
}

// ----------------------------------------------------------------------------
// Test 9: TestArch_NoSlogDefault
// ----------------------------------------------------------------------------
//
// `slog.Default()` is a package-level global. Production code MUST
// inject a `*slog.Logger` parameter — substituting loggers per-test
// for capture + per-request for correlation-ID enrichment requires
// the logger to be a dependency, not a global.
//
// Canon: Cheney "accept interfaces, return structs"; Mat Ryer
// "How I write HTTP services" (NewServer takes the logger explicitly);
// Khorikov §6 (mocking out cross-cutting concerns).
//
// EXCEPTION: cmd/*/main.go MAY call slog.Default() exactly once for
// bootstrap-time logging before the configured logger is constructed.
// Detection ignores cmd/ entirely.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_NoSlogDefault(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoSlogDefault", checkNoSlogDefault)
}

func checkNoSlogDefault(t *testing.T, root, ext string) []finding {
	t.Helper()
	// No allow-list. Every production caller MUST inject `*slog.Logger`
	// at construction; nil arrives → panic at NewX (Mat Ryer 2024 +
	// Khorikov §6 — dependencies enter via parameters, not globals).
	var out []finding
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			pkg, name := callPkgAndName(call.Fun)
			if pkg == "slog" && name == "Default" {
				out = append(out, finding{key: rel, msg: "slog.Default() (inject *slog.Logger instead)"})
			}
			return true
		})
	})
	return out
}

// ----------------------------------------------------------------------------
// Test 10: TestArch_HandlersInjectIDFactory
// ----------------------------------------------------------------------------
//
// Handlers that mint new aggregates do so via an injected
// `idFactory func() <Agg>.ID` field OR by accepting the ID from the
// command/request payload (idempotency-key flow). A direct
// `ids.NewV7()` / `uuid.New*()` call inside a handler method bakes the
// random source into the handler — breaking determinism + preventing
// replay-based testing.
//
// Detection: walk every method on a *Handler receiver in app/command/;
// flag CallExprs to `ids.NewV*`, `uuid.New*`.
//
// This is the handler counterpart of P1 #5 (no UUID generation in
// domain): the domain takes IDs as parameters, the handler is where
// minting is allowed — but ONLY via an injected factory so tests
// pin the value.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_HandlersInjectIDFactory(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_HandlersInjectIDFactory", checkHandlersInjectIDFactory)
}

func checkHandlersInjectIDFactory(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	type violation struct {
		file string
		line int
		fn   string
		expr string
	}
	var violations []violation

	for _, mod := range fxaModules(root) {
		dir := filepath.Join(filepath.Join(root, "internal"), mod, "app", "command")
		fxaWalk(t, ext, dir, false, func(path string, src []byte) {
			fset, f := parseFile(t, path, src)
			for _, decl := range f.Decls {
				fd, ok := decl.(*ast.FuncDecl)
				if !ok || fd.Recv == nil || fd.Body == nil {
					continue
				}
				if !isHandlerReceiver(fd.Recv) {
					continue
				}
				ast.Inspect(fd.Body, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					pkg, name := callPkgAndName(call.Fun)
					if (pkg == "ids" || pkg == "uuid") && strings.HasPrefix(name, "New") {
						violations = append(violations, violation{
							file: path,
							line: fset.Position(call.Pos()).Line,
							fn:   fd.Name.Name,
							expr: pkg + "." + name,
						})
					}
					return true
				})
			}
		})
	}

	for _, v := range violations {
		out = append(out, finding{key: fxaKey(root, v.file), msg: fmt.Sprintf("%s:%d", v.file, v.line)})
	}
	return out
}

// Sentinel so future maintainers see the canonical token constant
// without having to grep the token package.
var _ = token.GO
