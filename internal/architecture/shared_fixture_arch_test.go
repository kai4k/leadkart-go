// shared_fixture_arch_test.go — Fitness function for the shared
// testcontainer + pool pattern (Brandur / TDL canon, see
// internal/common/pgtest/).
//
// Background: tests sharing a Postgres pool per package fall into two
// MUTUALLY EXCLUSIVE buckets:
//
//   - Tenant-scoped:  uses fresh tenant.ID per test + RLS-bound ctx,
//                     calls t.Parallel(). Safe to run concurrently with
//                     siblings — RLS isolates rows by tenant.
//   - Cross-tenant:   reads/writes across tenants (outbox forwarder,
//                     platform-scope queries, count-all-rows asserts).
//                     Calls sharedPG.TruncateAll(t) to reset state; runs
//                     in Phase 1 SERIAL (NO t.Parallel).
//
// Go's testing package executes ALL non-parallel tests first (Phase 1)
// then resumes parallel tests together (Phase 2). The two buckets above
// land in opposite phases by design — they NEVER overlap, no race.
//
// THE FOOTGUN is a test that resets the shared container from Phase 2,
// while sibling tests read it. When that happens depends on the reset,
// because the two run at different times:
//
//   - TruncateAll wipes every table where it is called. A test that
//     truncates at its top level and THEN parallelizes read-only subtests
//     is safe: a parent's body runs to its end — every t.Run returns once
//     its subtest pauses — before the paused subtests resume. Only a wipe
//     placed after a t.Parallel() in the same closure lands in Phase 2.
//   - GiveBack does its work from a t.Cleanup, and giveback.go states the
//     rule: "It takes an ACCESS EXCLUSIVE lock, so give back only from
//     serial tests: the package's parallel tests run after them." A test
//     with a parallel subtest is not serial — its parent finishes only
//     after its subtests do, which the runner reaches in Phase 2. There
//     the give-back deletes the seeded rows and VACUUM FULLs each table
//     beside sibling tests reading them, and re-anchors the [Seeded]
//     statistics the plan gates price their plans on. So a give-back and
//     a t.Parallel() anywhere in the test are mutually exclusive.

package architecture_test

import (
	"go/ast"
	"strings"
	"testing"
)

// TestArch_TruncateAllImpliesSerial asserts that no test resets the package's shared Postgres
// container from Phase 2 — no test that runs t.Parallel() itself or whose subtests do. The reset is
// pgtest.Container.TruncateAll or pgtest.Container.GiveBack, called directly or through a
// same-directory helper that calls one.
func TestArch_TruncateAllImpliesSerial(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_TruncateAllImpliesSerial", checkNoParallelSharedFixtureReset)
}

// resetWhen tells when a container reset does its work relative to the test that asked for it.
type resetWhen int

const (
	resetAtCall  resetWhen = iota // wipes the tables where it stands
	resetAtClean                  // hands the container back from a t.Cleanup
)

// sharedFixtureReset reports whether name is a method that resets the package's shared test
// container — pgtest.Container.TruncateAll and pgtest.Container.GiveBack — and when it does its work.
func sharedFixtureReset(name string) (resetWhen, bool) {
	switch name {
	case "TruncateAll":
		return resetAtCall, true
	case "GiveBack":
		return resetAtClean, true
	}
	return 0, false
}

// archTestSource is one walked test file.
type archTestSource struct {
	rel string
	src []byte
	f   *ast.File
}

// resetSpan is one function literal of a function body, by source line.
type resetSpan struct {
	start, end int
	takesT     bool
}

// parallelCall is one t.Parallel() call: its line, and the literal whose closure holds it (0 for the
// body of the test itself).
type parallelCall struct {
	line   int
	holder int
}

// resetCall is one call that resets the shared container: its line, when the reset does its work, the
// literal the call sits in, the literal whose t it hands to a give-back (0 for the test's own t), and
// how the message should name it.
type resetCall struct {
	line   int
	when   resetWhen
	holder int
	owner  int
	what   string
}

func checkNoParallelSharedFixtureReset(t *testing.T, root, ext string) []finding {
	t.Helper()

	var files []archTestSource
	for _, top := range []string{"cmd", "internal"} {
		walkSources(t, root, top, ext, true, func(rel string, src []byte) {
			// The arch suite's own sources name these methods as their subject.
			if !strings.HasSuffix(rel, "_test.go") || strings.HasPrefix(rel, "internal/architecture/") {
				return
			}
			f := parseSource(t, rel, src)
			if f == nil {
				return
			}
			files = append(files, archTestSource{rel: rel, src: src, f: f})
		})
	}
	if len(files) == 0 {
		t.Fatalf("walked no test source under cmd or internal — the scope moved; a gate that reads nothing passes nothing")
	}

	// Pass 1: a package-level helper that resets the container resets it for whoever calls it, so a
	// test reaching a reset through a helper breaks the same invariant as calling the method itself.
	// Collect those helpers per directory, keyed by name.
	// shortcut: same directory, one level deep — a helper called by a helper is not followed, and a
	// reset inside a t.Cleanup callback is read as the reset it calls. Upgrade to a call graph if a
	// reset ever reaches a Phase 2 test through two hops.
	resetting := map[string]map[string]resetWhen{}
	for _, ts := range files {
		dir := dirOf(ts.rel)
		for _, decl := range ts.f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil || fd.Recv != nil || isTestEntryPoint(fd.Name.Name) {
				continue
			}
			when, ok := helperReset(ts, fd)
			if !ok {
				continue
			}
			if resetting[dir] == nil {
				resetting[dir] = map[string]resetWhen{}
			}
			resetting[dir][fd.Name.Name] = when
		}
	}

	var out []finding
	for _, ts := range files {
		dir := dirOf(ts.rel)
		for _, decl := range ts.f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil || fd.Recv != nil || !isTestEntryPoint(fd.Name.Name) {
				continue
			}
			if msg, bad := parallelResetHazard(ts, fd, resetting[dir]); bad {
				out = append(out, finding{key: ts.rel + ":" + fd.Name.Name, msg: msg})
			}
		}
	}
	return out
}

// parallelResetHazard reports whether this test runs a reset of the shared container from Phase 2,
// with the message naming the two lines at fault.
func parallelResetHazard(ts archTestSource, fd *ast.FuncDecl, helpers map[string]resetWhen) (string, bool) {
	spans := literalsOf(ts.f, ts.src, fd.Body)
	parallels := parallelCallsIn(ts.f, ts.src, fd.Body, spans, testingTNames(fd.Type.Params, fd.Body))

	for _, rc := range resetCallsIn(ts.f, ts.src, fd.Body, spans, helpers) {
		for _, p := range parallels {
			switch {
			case rc.when == resetAtClean && inLiteral(spans, rc.owner, p.line):
				// The cleanup belongs to that t, and the test holding it resumes — and so finishes —
				// only after this parallel subtest.
				return "line " + itoa(p.line) + " calls t.Parallel() and line " + itoa(rc.line) + " resets the shared container from a cleanup (" + rc.what +
					") — a test with a parallel subtest finishes in Phase 2, so the give-back deletes rows and VACUUM FULLs its tables while sibling tests read them, and re-anchors the statistics their plan gates price on; keep the reset and make the test serial (drop t.Parallel(), and cite it with an inline // arch-test:serial on the t.Run), or keep t.Parallel() and isolate by tenant instead", true
			case rc.when == resetAtCall && p.holder == rc.holder && p.line < rc.line:
				// One closure, and the pause comes first: everything after it runs in Phase 2.
				return "line " + itoa(p.line) + " calls t.Parallel() and line " + itoa(rc.line) + " wipes the shared container (" + rc.what +
					") after it in the same closure — a test resumes in Phase 2 at the pause, so the wipe runs beside the package's other parallel tests; move the reset above the pause, or keep it here and isolate by tenant instead", true
			}
		}
	}
	return "", false
}

// helperReset reports whether a package-level function resets the shared container, and when. A
// deferred reset — a give-back, or any reset inside a callback — wins: its work lands wherever the
// cleanup does.
func helperReset(ts archTestSource, fd *ast.FuncDecl) (resetWhen, bool) {
	calls := resetCallsIn(ts.f, ts.src, fd.Body, literalsOf(ts.f, ts.src, fd.Body), nil)
	for _, rc := range calls {
		if rc.when == resetAtClean || rc.holder != 0 {
			return resetAtClean, true
		}
	}
	if len(calls) == 0 {
		return 0, false
	}
	return calls[0].when, true
}

// resetCallsIn returns every call the function makes that resets the shared container: the two
// methods, and same-directory helpers that call one (helpers is nil where only the methods count).
func resetCallsIn(f *ast.File, src []byte, body *ast.BlockStmt, spans []resetSpan, helpers map[string]resetWhen) []resetCall {
	var out []resetCall
	ast.Inspect(body, func(c ast.Node) bool {
		call, ok := c.(*ast.CallExpr)
		if !ok {
			return true
		}
		name := calleeName(call.Fun)
		when, ok := sharedFixtureReset(name)
		what := name
		if !ok {
			if when, ok = helpers[name]; !ok {
				return true
			}
			what = name + " (a helper that resets the container)"
		}
		line := lineAt(f, src, call.Pos())
		holder, _ := holderSpan(spans, line)
		out = append(out, resetCall{line: line, when: when, holder: holder, owner: ownerSpan(spans, line), what: what})
		return true
	})
	return out
}

// parallelCallsIn returns every t.Parallel() call in the function — its own body and its literals.
func parallelCallsIn(f *ast.File, src []byte, body *ast.BlockStmt, spans []resetSpan, tNames map[string]bool) []parallelCall {
	var out []parallelCall
	ast.Inspect(body, func(c ast.Node) bool {
		call, ok := c.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Parallel" {
			return true
		}
		if id, ok := sel.X.(*ast.Ident); !ok || !tNames[id.Name] {
			return true
		}
		line := lineAt(f, src, call.Pos())
		holder, _ := holderSpan(spans, line)
		out = append(out, parallelCall{line: line, holder: holder})
		return true
	})
	return out
}

// literalsOf returns the function literals of a body as line spans. A span holds a line when
// start <= line <= end, and the narrowest holder of a line is the innermost literal.
func literalsOf(f *ast.File, src []byte, body *ast.BlockStmt) []resetSpan {
	var out []resetSpan
	if body == nil {
		return out
	}
	ast.Inspect(body, func(n ast.Node) bool {
		lit, ok := n.(*ast.FuncLit)
		if !ok {
			return true
		}
		out = append(out, resetSpan{
			start:  lineAt(f, src, lit.Pos()),
			end:    lineAt(f, src, lit.End()),
			takesT: isTestingTFunc(lit.Type.Params),
		})
		return true
	})
	return out
}

// holderSpan returns the innermost literal holding line, as its start line — the identity of that
// literal, 0 for the body of the function itself.
func holderSpan(spans []resetSpan, line int) (int, bool) {
	best, width := 0, -1
	for _, s := range spans {
		if s.start <= line && line <= s.end && (width < 0 || s.end-s.start < width) {
			best, width = s.start, s.end-s.start
		}
	}
	return best, width >= 0
}

// ownerSpan returns the literal whose *testing.T a call at line hands to a give-back: the innermost
// literal taking one, or 0 for the test's own t.
func ownerSpan(spans []resetSpan, line int) int {
	best, width := 0, -1
	for _, s := range spans {
		if s.takesT && s.start <= line && line <= s.end && (width < 0 || s.end-s.start < width) {
			best, width = s.start, s.end-s.start
		}
	}
	return best
}

// inLiteral reports whether line falls inside the literal that starts at holder — or anywhere in the
// function, when holder is 0, the function's own body being the widest of its closures.
func inLiteral(spans []resetSpan, holder, line int) bool {
	if holder == 0 {
		return true
	}
	for _, s := range spans {
		if s.start == holder {
			return s.start <= line && line <= s.end
		}
	}
	return false
}

// testingTNames returns every identifier in the function that is a *testing.T: the test's own
// parameter and the parameter of each of its literals, subtests included.
func testingTNames(params *ast.FieldList, body *ast.BlockStmt) map[string]bool {
	names := namesOfT(params)
	ast.Inspect(body, func(n ast.Node) bool {
		if lit, ok := n.(*ast.FuncLit); ok {
			for name := range namesOfT(lit.Type.Params) {
				names[name] = true
			}
		}
		return true
	})
	return names
}

// isTestingTFunc reports whether a parameter list declares a *testing.T (or *testing.B).
func isTestingTFunc(params *ast.FieldList) bool {
	return len(namesOfT(params)) > 0
}

// namesOfT returns the parameters of a list whose type is *testing.T or *testing.B.
func namesOfT(params *ast.FieldList) map[string]bool {
	out := map[string]bool{}
	if params == nil {
		return out
	}
	for _, p := range params.List {
		star, ok := p.Type.(*ast.StarExpr)
		if !ok {
			continue
		}
		sel, ok := star.X.(*ast.SelectorExpr)
		if !ok {
			continue
		}
		pkg, ok := sel.X.(*ast.Ident)
		if !ok || pkg.Name != "testing" || (sel.Sel.Name != "T" && sel.Sel.Name != "B") {
			continue
		}
		for _, n := range p.Names {
			out[n.Name] = true
		}
	}
	return out
}

// calleeName returns the name a call invokes: the function's for a plain call, the method's for a
// selector.
func calleeName(fun ast.Expr) string {
	switch v := fun.(type) {
	case *ast.Ident:
		return v.Name
	case *ast.SelectorExpr:
		return v.Sel.Name
	}
	return ""
}

// isTestEntryPoint reports whether name is a Test* function that runs in the two-phase schedule.
// TestMain is not: it has no *testing.T to parallelize with.
func isTestEntryPoint(name string) bool {
	return strings.HasPrefix(name, "Test") && name != "TestMain"
}

// dirOf returns the directory part of a slash path.
func dirOf(slash string) string {
	return slash[:strings.LastIndex(slash, "/")]
}
