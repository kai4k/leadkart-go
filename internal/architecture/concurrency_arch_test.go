// concurrency_arch_test.go — Principle 8: Concurrency Safety.
//
// Bryan Mills GopherCon 2018: concurrency is bounded, ctx-aware, goroutine-leak-free.
// No naked goroutines in request paths; channel buffers bounded; integration
// tests wire goleak.

package architecture_test

import (
	"fmt"
	"go/ast"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestArch_NoNakedGoroutinesInHandlers asserts app/command/ and app/query/ have
// no `go` statements. Background work goes through outbox + subscriber.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_NoNakedGoroutinesInHandlers(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoNakedGoroutinesInHandlers", checkNoNakedGoroutinesInHandlers)
}

func checkNoNakedGoroutinesInHandlers(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		mod, rest, ok := internalModuleOf(goModule + rel)
		if !ok || mod == "common" || mod == "architecture" || !(under(rest, "app/command") || under(rest, "app/query")) {
			return
		}
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		hit := false
		ast.Inspect(f, func(n ast.Node) bool {
			if _, ok := n.(*ast.GoStmt); ok {
				hit = true
			}
			return !hit
		})
		if hit {
			out = append(out, finding{key: rel, msg: "`go ...` inside a command/query handler; background work goes through outbox + subscriber"})
		}
	})
	return out
}

// TestArch_BoundedChannelBuffers asserts make(chan T, N) with N > 1024 or a
// non-literal carries arch-test:bounded-justified.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_BoundedChannelBuffers(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_BoundedChannelBuffers", checkBoundedChannelBuffers)
}

func checkBoundedChannelBuffers(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	type violation struct {
		file string
		line int
		got  string
	}
	var violations []violation

	fxaWalk(t, ext, filepath.Join(root, "internal"), false, func(path string, src []byte) {
		fset, f := parseFile(t, path, src)
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			id, ok := call.Fun.(*ast.Ident)
			if !ok || id.Name != "make" {
				return true
			}
			if len(call.Args) < 2 {
				return true
			}
			// First arg must be a chan type.
			if _, ok := call.Args[0].(*ast.ChanType); !ok {
				return true
			}
			pos := fset.Position(call.Pos())
			lineText := readLine(string(src), pos.Line)
			if hasArchTestDirective(lineText, "bounded-justified") {
				return true
			}
			// Buffer arg.
			bufArg := call.Args[1]
			lit, ok := bufArg.(*ast.BasicLit)
			if !ok {
				violations = append(violations, violation{
					file: path,
					line: pos.Line,
					got:  "non-literal buffer (justify with // arch-test:bounded-justified)",
				})
				return true
			}
			if lit.Kind != token.INT {
				return true
			}
			bufSize, err := strconv.Atoi(lit.Value)
			if err != nil {
				return true
			}
			if bufSize > 1024 {
				violations = append(violations, violation{
					file: path,
					line: pos.Line,
					got:  "buffer = " + lit.Value,
				})
			}
			return true
		})
	})

	for _, v := range violations {
		out = append(out, finding{key: fxaKey(root, v.file), msg: fmt.Sprintf("%s:%d — %s", v.file, v.line, v.got)})
	}
	return out
}

// TestArch_GoleakInIntegrationTests asserts every package with
// *_integration_test.go files has a TestMain using goleak.VerifyTestMain or
// goleak.Find. ADR 0019 + uber-go/goleak README.
func TestArch_GoleakInIntegrationTests(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_GoleakInIntegrationTests", checkGoleakInIntegrationTests)
}

func checkGoleakInIntegrationTests(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	type violation struct {
		dir string
	}
	var violations []violation

	seenDirs := map[string]bool{}
	_ = filepath.WalkDir(filepath.Join(root, "internal"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if !strings.HasSuffix(path, "_integration_test"+ext) {
			return nil
		}
		seenDirs[filepath.Dir(path)] = true
		return nil
	})

	for dir := range seenDirs {
		hasGoleak := false
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !strings.HasSuffix(e.Name(), ext) {
				continue
			}
			raw, rerr := os.ReadFile(filepath.Join(dir, e.Name()))
			if rerr != nil {
				continue
			}
			text := string(raw)
			if strings.Contains(text, "goleak.VerifyTestMain") ||
				strings.Contains(text, "goleak.Find") {
				hasGoleak = true
				break
			}
		}
		if !hasGoleak {
			violations = append(violations, violation{dir: dir})
		}
	}

	for _, v := range violations {
		out = append(out, finding{fxaKey(root, v.dir), v.dir + ": integration-test package does not wire goleak (goleak.VerifyTestMain; ADR 0019)"})
	}
	return out
}

// TestArch_NoTimeSleepInRequestPath asserts app/ and ports/ don't call
// time.Sleep. Use ctx-aware backoff instead.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_NoTimeSleepInRequestPath(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoTimeSleepInRequestPath", checkNoTimeSleepInRequestPath)
}

func checkNoTimeSleepInRequestPath(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		mod, rest, ok := internalModuleOf(goModule + rel)
		if !ok || mod == "common" || mod == "architecture" || !(under(rest, "app") || under(rest, "ports")) {
			return
		}
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		hit := false
		ast.Inspect(f, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if pkg, name := callPkgAndName(call.Fun); pkg == "time" && name == "Sleep" {
					hit = true
				}
			}
			return !hit
		})
		if hit {
			out = append(out, finding{key: rel, msg: "time.Sleep in the request path; use a ctx-aware backoff (ticker + select on ctx.Done)"})
		}
	})
	return out
}

// TestArch_NoGooseGlobalSettersInTests asserts no test opens its database with
// goose.OpenDBWithDriver or sets goose's dialect directly. Both write goose's
// package-level dialect, which races any parallel migration test reading it
// (Go main CI 50197504271: two parallel subtests, race detected). Open with
// sql.Open("pgx", dsn) and set the dialect once through pg.EnsureGooseDialect.
func TestArch_NoGooseGlobalSettersInTests(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoGooseGlobalSettersInTests", checkNoGooseGlobalSetters)
}

// checkNoGooseGlobalSetters reports every test source under root that calls a goose
// function writing the package-level dialect. internal/architecture is skipped: its
// gates name the banned calls as text.
func checkNoGooseGlobalSetters(t *testing.T, root, ext string) []finding {
	t.Helper()
	banned := []string{"goose.OpenDBWithDriver(", "goose.SetDialect("}
	var out []finding
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel == "internal/architecture" || d.Name() == ".git" || d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, "_test"+ext) {
			return nil
		}
		raw, rerr := os.ReadFile(path)
		if rerr != nil {
			return nil
		}
		for _, b := range banned {
			if strings.Contains(string(raw), b) {
				out = append(out, finding{key: rel + ":" + strings.TrimSuffix(b, "("), msg: "writes goose's package-level dialect; open with sql.Open(\"pgx\", dsn) and call pg.EnsureGooseDialect"})
			}
		}
		return nil
	})
	return out
}
