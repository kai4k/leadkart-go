// testing_arch_test.go — Principle J: Testing discipline.
//
// ADR 0019 locks the testing stack: stdlib testing + go-cmp +
// testify/require + testcontainers-go + goleak. Drift here is an
// expensive class of "tests-pass-locally-fail-in-CI" pain.
//
// Cited canon:
//   - ADR 0019
//   - testify README — require vs assert distinction
//   - go-cmp package godoc — cmp.Diff over reflect.DeepEqual
//   - testcontainers-go canonical helper pattern

package architecture_test

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// ----------------------------------------------------------------------------
// J1: TestArch_TestcontainersViaCanonicalHelper
// ----------------------------------------------------------------------------
//
// `testcontainers.GenericContainer` is the low-level API; the repo
// has a typed helper (`pg.StartContainer` etc.) that hides Postgres
// boilerplate. Calling Generic directly skips the helper's RLS +
// goose-migration setup, causing tests to pass locally but fail in
// CI when those steps were needed.
func TestArch_TestcontainersViaCanonicalHelper(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_TestcontainersViaCanonicalHelper", checkTestcontainersViaCanonicalHelper)
}

func checkTestcontainersViaCanonicalHelper(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding

	fxaWalk(t, ext, filepath.Join(root, "internal"), true, func(path string, src []byte) {
		key := fxaKey(root, path)
		slash := "/" + key
		if strings.Contains(slash, "/common/pg/") {
			return
		}
		// The arch suite itself references both strings in godoc;
		// exempt this package.
		if strings.Contains(slash, "/architecture/") {
			return
		}
		if strings.Contains(stripGoComments(string(src)), "testcontainers.GenericContainer") {
			out = append(out, finding{key, "testcontainers.GenericContainer used outside common/pg/ helper — use pg.StartContainer"})
		}
	})
	return out
}

// ----------------------------------------------------------------------------
// J2: TestArch_CmpDiffOverReflectDeepEqual
// ----------------------------------------------------------------------------
//
// `reflect.DeepEqual` returns bool; `cmp.Diff` returns a readable
// difference. ADR 0019 standardises on cmp.Diff for test
// comparisons — readable failures > yes/no failures.
func TestArch_CmpDiffOverReflectDeepEqual(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_CmpDiffOverReflectDeepEqual", checkCmpDiffOverReflectDeepEqual)
}

func checkCmpDiffOverReflectDeepEqual(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	base := filepath.Join(root, "internal")

	fxaWalk(t, ext, base, true, func(path string, src []byte) {
		if !strings.HasSuffix(path, "_test.go") {
			return
		}
		slash := pathToSlash(path)
		if strings.Contains("/"+fxaKey(root, path), "/architecture/") {
			return
		}
		body := stripGoComments(string(src))
		if strings.Contains(body, "reflect.DeepEqual") {
			out = append(out, finding{fxaKey(root, path), slash + " uses reflect.DeepEqual — use cmp.Diff (ADR 0019)"})
		}
	})

	return out
}

// ----------------------------------------------------------------------------
// J3: TestArch_RequireForFatalAssertOtherwise
// ----------------------------------------------------------------------------
//
// Soft conventional check: test files in adapters/ (integration
// tests) tend to call BOTH require.NoError (fatal stop) and
// assert.Equal (continue) — the distinction is load-bearing.
//
// Predicate: any test file using testify's assert MUST also use
// testify's require (i.e. tests deciding between fatal/continue
// per assertion).
func TestArch_RequireForFatalAssertOtherwise(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_RequireForFatalAssertOtherwise", checkRequireForFatalAssertOtherwise)
}

func checkRequireForFatalAssertOtherwise(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding

	fxaWalk(t, ext, filepath.Join(root, "internal"), true, func(path string, src []byte) {
		if !strings.HasSuffix(path, "_test.go") {
			return
		}
		body := string(src)
		// Files importing /assert without /require are suspicious —
		// every assert is implicitly "continue", which hides early
		// failures behind cascading later assertion noise.
		hasAssert := strings.Contains(body, `"github.com/stretchr/testify/assert"`)
		hasReq := strings.Contains(body, `"github.com/stretchr/testify/require"`)
		if hasAssert && !hasReq {
			out = append(out, finding{fxaKey(root, path), "test file imports testify/assert but NOT testify/require — fatal-vs-continue distinction lost"})
		}
	})
	return out
}

// ----------------------------------------------------------------------------
// J4: TestArch_TestFakesInModuleTestPackage
// ----------------------------------------------------------------------------
//
// Identical predicate to T7 (TestArch_TestFakesInTestPackage). The
// brief lists it under both T + J; we satisfy both by anchoring the
// shared predicate in T7. Here we widen the check to the broader
// "no production fakes" hygiene: types matching Fake*/Stub*/Mock*
// in non-test files outside <module>test/.
//
// Implemented in layout_arch_test.go::TestArch_TestFakesInTestPackage.
func TestArch_TestFakesInModuleTestPackage(t *testing.T) {
	t.Parallel()
	// Same predicate as T7; own fixture proves the J-taxonomy entry bites too.
	runGate(t, "TestArch_TestFakesInModuleTestPackage", checkTestFakesInTestPackage)
}

// ----------------------------------------------------------------------------
// J5: TestArch_TableDrivenWithTRun
// ----------------------------------------------------------------------------
//
// Tests with > 3 cases SHOULD use `t.Run(tc.name, ...)` subtests.
// Without it, `go test -run TestX/specific_case` doesn't work + a
// single failure halts the remainder.
//
// Soft predicate: any test file with a `[]struct{ name string;
// ... }` slice of length > 3 AND no `t.Run(` reference is flagged.
//
// Hard to detect reliably without symbol-resolution; use a coarse
// proxy: count `name:` field tags in test files; if a file has
// many cases but no t.Run, flag.
func TestArch_TableDrivenWithTRun(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_TableDrivenWithTRun", checkTableDrivenWithTRun)
}

func checkTableDrivenWithTRun(t *testing.T, root, ext string) []finding {
	t.Helper()
	caseRE := regexp.MustCompile(`\bname:\s+"`)
	var out []finding

	fxaWalk(t, ext, filepath.Join(root, "internal"), true, func(path string, src []byte) {
		if !strings.HasSuffix(path, "_test.go") {
			return
		}
		body := string(src)
		cases := len(caseRE.FindAllString(body, -1))
		if cases <= 3 {
			return
		}
		if !strings.Contains(body, "t.Run(") {
			out = append(out, finding{fxaKey(root, path), itoa(cases) + " cases without t.Run (no per-case isolation)"})
		}
	})
	return out
}

// (compile-anchor for filepath import)
var _ = filepath.Join
