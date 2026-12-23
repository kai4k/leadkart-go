// generics_arch_test.go — Principle K: Generics discipline.
//
// Generics are used for containers (pagination.Page[T]) and to eliminate
// untyped `any` returns. Over-abstraction is an anti-pattern (ILT talks).

package architecture_test

import (
	"go/ast"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestArch_PaginationUsesGenericPage asserts query handlers returning *Page
// use pagination.Page[T], not hand-rolled types (ADR 0038).
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_PaginationUsesGenericPage(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_PaginationUsesGenericPage", checkPaginationUsesGenericPage)
}

func checkPaginationUsesGenericPage(t *testing.T, root, ext string) []finding {
	t.Helper()
	// Function returns that look like `*FooPage` / `FooPage` (not the generic `Page`).
	re := regexp.MustCompile(`\)\s*\(\s*\*?(\w+Page)\b,\s*error\s*\)`)
	var out []finding
	walkModuleSub(t, root, ext, "app/query", func(rel string, src []byte) {
		body := stripGoComments(string(src))
		for _, m := range re.FindAllStringSubmatch(body, -1) {
			if m[1] != "Page" && !strings.Contains(body, "pagination.Page[") {
				out = append(out, finding{key: rel, msg: "returns hand-rolled " + m[1] + "; use pagination.Page[T] (ADR 0038)"})
			}
		}
	})
	return out
}

// TestArch_NoAnyInExportedReturns asserts exported functions in app/ and
// adapters/ don't return any or interface{}.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_NoAnyInExportedReturns(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoAnyInExportedReturns", checkNoAnyInExportedReturns)
}

func checkNoAnyInExportedReturns(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	base := filepath.Join(root, "internal")

	for _, mod := range fxaModules(root) {
		for _, layer := range []string{"app", "adapters"} {
			dir := filepath.Join(base, mod, layer)
			fxaWalk(t, ext, dir, false, func(path string, src []byte) {
				slash := pathToSlash(path)
				if strings.Contains(slash, "/adapters/db/") {
					return
				}
				_, file := parseFile(t, path, src)
				ast.Inspect(file, func(n ast.Node) bool {
					fd, ok := n.(*ast.FuncDecl)
					if !ok || !fd.Name.IsExported() {
						return true
					}
					if fd.Type.Results == nil {
						return true
					}
					for _, r := range fd.Type.Results.List {
						if id, ok := r.Type.(*ast.Ident); ok && id.Name == "any" {
							out = append(out, finding{fxaKey(root, path) + ":" + fd.Name.Name, slash + ": " + fd.Name.Name + " returns any"})
						}
						if it, ok := r.Type.(*ast.InterfaceType); ok && it.Methods != nil && len(it.Methods.List) == 0 {
							out = append(out, finding{fxaKey(root, path) + ":" + fd.Name.Name, slash + ": " + fd.Name.Name + " returns interface{}"})
						}
					}
					return true
				})
			})
		}
	}

	return out
}

// TestArch_GenericConstraintsExplicit asserts exported generic types/funcs
// don't use bare `[T any]` without arch-test:bare-any-generic opt-out.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_GenericConstraintsExplicit(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_GenericConstraintsExplicit", checkGenericConstraintsExplicit)
}

func checkGenericConstraintsExplicit(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	base := filepath.Join(root, "internal")
	bareAnyRE := regexp.MustCompile(`\[(\w+)\s+any\]`)

	fxaWalk(t, ext, base, false, func(path string, src []byte) {
		slash := pathToSlash(path)
		if strings.Contains(slash, "/adapters/db/") {
			return
		}
		body := string(src)
		lines := strings.Split(body, "\n")
		for i, ln := range lines {
			if !bareAnyRE.MatchString(ln) {
				continue
			}
			if strings.Contains(ln, "arch-test:bare-any-generic") {
				continue
			}
			// Unexported funcs/types: package-private, skip.
			trimmed := strings.TrimSpace(ln)
			if strings.HasPrefix(trimmed, "func ") {
				// Walk back to the func keyword on the same line; check
				// the name capitalisation.
				if idx := strings.Index(trimmed, "func "); idx >= 0 {
					rest := trimmed[idx+5:]
					// Skip receiver parens.
					if strings.HasPrefix(rest, "(") {
						if close := strings.Index(rest, ")"); close >= 0 {
							rest = strings.TrimSpace(rest[close+1:])
						}
					}
					if len(rest) > 0 && rest[0] >= 'a' && rest[0] <= 'z' {
						continue
					}
				}
			}
			if strings.HasPrefix(trimmed, "type ") {
				rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "type "))
				if len(rest) > 0 && rest[0] >= 'a' && rest[0] <= 'z' {
					continue
				}
			}
			out = append(out, finding{fxaKey(root, path), slash + ":" + itoa(i+1) + " exported generic uses [T any] without explicit constraint"})
		}
	})

	return out
}
