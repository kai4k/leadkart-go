// one_isolation_pattern_arch_test.go — Fitness function for the one way a test gets its database.
//
// Every integration test owns a database: pgtest clones the migrated template for the test's first
// request (Pool(t), AppDSN(t), OwnerDSN(t) or Server.Database(t)) and drops it when the test ends.
// Nothing is shared between tests, so nothing needs resetting and every test may run in parallel.
// A test that finds its own database — reading the server's URL from the environment — steps outside
// that pattern and shares state the clone was there to prevent.

package architecture_test

import (
	"go/ast"
	"strconv"
	"strings"
	"testing"
)

// TestArch_OneIsolationPattern asserts that no test source outside internal/common/pgtest names the
// test server's connection variable: databases come from the pgtest API, and only from it.
func TestArch_OneIsolationPattern(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_OneIsolationPattern", checkOneIsolationPattern)
}

func checkOneIsolationPattern(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	seen := 0
	for _, top := range []string{"cmd", "internal"} {
		walkSources(t, root, top, ext, true, func(rel string, src []byte) {
			if !strings.HasSuffix(rel, "_test.go") || strings.HasPrefix(rel, "internal/common/pgtest/") || strings.HasPrefix(rel, "internal/architecture/") {
				return
			}
			f := parseSource(t, rel, src)
			if f == nil {
				return
			}
			seen++
			ast.Inspect(f, func(n ast.Node) bool {
				lit, ok := n.(*ast.BasicLit)
				if !ok {
					return true
				}
				if s, err := strconv.Unquote(lit.Value); err == nil && strings.Contains(s, "DATABASE_URL") {
					out = append(out, finding{key: rel + ":" + strconv.Itoa(lineAt(f, src, lit.Pos())), msg: "reads a database URL from the environment — get the database from pgtest (Pool(t), AppDSN(t), OwnerDSN(t), Server.Database(t)) so the test owns a clone of the template"})
				}
				return true
			})
		})
	}
	if seen == 0 {
		t.Fatalf("walked no test source under cmd or internal — the scope moved; a gate that reads nothing passes nothing")
	}
	return out
}
