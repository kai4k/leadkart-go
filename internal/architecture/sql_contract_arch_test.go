// sql_contract_arch_test.go — Fitness function for ADR 0062's
// "adapter integration tests are SQL-contract-only" rule.
//
// THE RULE: every Test* function in `*_repository_pg_test.go` /
// `*_pg_integration_test.go` files MUST declare WHY it justifies
// the testcontainer cost. Either:
//
//   (a) The file's header doc-block contains "SQL-CONTRACT COVERAGE"
//       (the file's scope is documented at the top — appropriate when
//       most tests in the file share the same SQL-contract category)
//
//   (b) The test body contains an inline `// SQL-contract: <what>`
//       comment naming the specific SQL behavior it asserts (RLS,
//       23505 translation, JSONB round-trip, partial-unique-index,
//       outbox-row write, EXPLAIN-under-RLS index, DB trigger, etc.)
//
// Failure to declare means the test is either:
//   - Duplicating fake-covered unit-test coverage (delete it), OR
//   - Testing something SQL-specific without saying what (add the
//     marker so review can verify the claim)
//
// The rule prevents drift back to "every business rule gets its own
// integration test" which is what produced the 80+ integration test
// baseline before the TDL-canon cleanup.
//
// arch-test:parallel-safe-file — file-walk + regex; no shared state.

package architecture_test

import (
	"go/ast"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestArch_AdapterIntegrationTestsHaveSQLContractMarker asserts every
// adapter integration test file (path ending `_repository_pg_test.go`
// or `_pg_integration_test.go`) carries a SQL-contract declaration —
// either file-level or per-test.
//
// Reference shape:
//   - File-level: `// SQL-CONTRACT COVERAGE for this file (ADR 0062 ...)`
//     near the top of the file. See
//     internal/identity/adapters/role_repository_pg_test.go for the
//     canonical pattern.
//   - Per-test: `// SQL-contract: <what>` comment above or inside the
//     Test* func body. See
//     internal/identity/adapters/tenant_repository_pg_test.go's
//     TestTenantRepository_Add_PersistsOutboxEventInSameTx for the
//     canonical pattern.
func TestArch_AdapterIntegrationTestsHaveSQLContractMarker(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_AdapterIntegrationTestsHaveSQLContractMarker", checkAdapterIntegrationTestsHaveSQLContractMarker)
}

func checkAdapterIntegrationTestsHaveSQLContractMarker(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	examined := 0

	fileLevelMarkerRE := regexp.MustCompile(`(?i)SQL[-_ ]CONTRACT[-_ ]COVERAGE`)
	perTestMarkerRE := regexp.MustCompile(`(?i)//\s*SQL[-_ ]contract\s*:`)

	walkSources(t, root, "internal", ext, true, func(rel string, src []byte) {
		// Scope: only adapter integration test files.
		if !strings.Contains(rel, "/adapters/") {
			return
		}
		base := filepath.Base(rel)
		isAdapterIntTest := strings.HasSuffix(base, "_repository_pg_test.go") ||
			strings.HasSuffix(base, "_pg_integration_test.go") ||
			(strings.HasSuffix(base, "_pg_test.go") && strings.Contains(base, "repository"))
		if !isAdapterIntTest {
			return
		}
		examined++
		body := string(src)
		// File-level marker exempts the whole file — the header
		// documents the SQL-contract scope.
		if fileLevelMarkerRE.MatchString(body) {
			return
		}
		// Per-test check: every Test* func MUST have an inline
		// `// SQL-contract: ...` marker within the test body or its
		// preceding godoc.
		_, f := parseFile(t, rel, src)
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			name := fd.Name.Name
			if name == "TestMain" || !strings.HasPrefix(name, "Test") ||
				strings.HasPrefix(name, "TestArch_") || strings.HasPrefix(name, "TestMeta_") {
				continue
			}
			// Slice the source from the start of the docblock window
			// (~400 bytes preceding the func) through the end of the
			// func body. Any SQL-contract marker in that window counts.
			windowStart := max(int(fd.Pos())-1-400, 0)
			end := min(int(fd.End()), len(body))
			if perTestMarkerRE.MatchString(body[windowStart:end]) {
				continue
			}
			out = append(out, finding{rel + ":" + name, "adapter integration test without a `// SQL-contract: <what>` marker or file-level `SQL-CONTRACT COVERAGE` header (ADR 0062) — if it is not SQL-specific, delete it: the aggregate's <aggregate>test.FakeRepository covers it"})
		}
	})
	return append(out, vacuous(examined, "adapter integration test file")...)
}
