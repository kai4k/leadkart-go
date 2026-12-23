// performance_arch_test.go — Principle 13: Performance Discipline.
//
// Per ADR 0038 (keyset pagination + EXPLAIN tests), Brandur "Postgres
// for everything" + connection-pool sizing, Mat Ryer "How I write HTTP
// services" (explicit timeouts), and CLAUDE.md pagination clamp doctrine.
//
// Tests in this file:
//   89. TestArch_KeysetQueryEXPLAINTest
//   90. TestArch_NoNPlusOneInLoops
//   91. TestArch_HTTPTimeoutsSetExplicit
//   92. TestArch_PgxpoolConfigBounded
//   93. TestArch_NoUnboundedQueriesOnUserInput

package architecture_test

import (
	"fmt"
	"go/ast"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// ----------------------------------------------------------------------------
// Test 89: TestArch_KeysetQueryEXPLAINTest
// ----------------------------------------------------------------------------
//
// Every adapter with a `*Page` repo method has a sibling
// `*_explain_integration_test.go` file, and that file runs (TestArch_NoUnconditionalTSkip
// refuses a placeholder that always skips): the EXPLAIN gate prevents regression.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_KeysetQueryEXPLAINTest(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_KeysetQueryEXPLAINTest", checkKeysetQueryEXPLAINTest)
}

func checkKeysetQueryEXPLAINTest(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	pageMethodRE := regexp.MustCompile(`func\s+\(\s*\w+\s+\*?\w+\s*\)\s+\w*Page\(`)

	// Files that DO ship a sibling explain test.
	hasExplain := map[string]bool{}
	_ = pageMethodRE
	for _, mod := range fxaModules(root) {
		adaptersDir := filepath.Join(filepath.Join(root, "internal"), mod, "adapters")
		fxaWalk(t, ext, adaptersDir, true, func(path string, _ []byte) {
			if strings.HasSuffix(pathToSlash(path), "_explain_integration_test.go") {
				hasExplain[filepath.Dir(path)] = true
			}
		})
	}

	type violation struct {
		file string
		fn   string
	}
	var violations []violation

	for _, mod := range fxaModules(root) {
		adaptersDir := filepath.Join(filepath.Join(root, "internal"), mod, "adapters")
		fxaWalk(t, ext, adaptersDir, false, func(path string, src []byte) {
			text := string(src)
			for _, line := range strings.Split(text, "\n") {
				if pageMethodRE.MatchString(line) {
					dir := filepath.Dir(path)
					if hasExplain[dir] {
						continue
					}
					violations = append(violations, violation{file: path, fn: line})
				}
			}
		})
	}

	for _, v := range violations {
		out = append(out, finding{key: fxaKey(root, v.file), msg: fmt.Sprintf("Page method without EXPLAIN test: %s", strings.TrimSpace(v.fn))})
	}
	return out
}

// ----------------------------------------------------------------------------
// Test 90: TestArch_NoNPlusOneInLoops
// ----------------------------------------------------------------------------
//
// Static N+1 detection in Go is research-grade (Rails' `bullet` has no
// Go equivalent). The Go-canonical detection vector is RUNTIME via
// pgx.QueryTracer (the same hook otelpgx uses) — implement a counting
// tracer and assert per-request query-count budgets in integration
// tests.
//
// This static AST pass is a CHEAP early-warning supplement: flag the
// most-obvious anti-pattern — `for x := range coll { repo.Get*(x) }` —
// at PR time. The runtime detector (counting QueryTracer wired into
// integration tests) is the load-bearing check.
//
// Per Brandur "What I learned running Postgres at scale": N+1 is the
// most common DB perf bug; static catches the easy ones, runtime
// catches the hard ones.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_NoNPlusOneInLoops(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoNPlusOneInLoops", checkNoNPlusOneInLoops)
}

func checkNoNPlusOneInLoops(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	walkModuleSub(t, root, ext, "app", func(rel string, src []byte) {
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		ast.Inspect(f, func(n ast.Node) bool {
			rs, ok := n.(*ast.RangeStmt)
			if !ok || rs.Body == nil {
				return true
			}
			ast.Inspect(rs.Body, func(inner ast.Node) bool {
				call, ok := inner.(*ast.CallExpr)
				if !ok {
					return true
				}
				name := callName(call.Fun)
				if !strings.HasPrefix(name, "Get") && !strings.HasPrefix(name, "Find") {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				recvText := exprText(sel.X)
				if !strings.Contains(recvText, "repo") &&
					!strings.Contains(recvText, "Repo") &&
					!strings.Contains(recvText, "h.") {
					return true
				}
				out = append(out, finding{key: rel + ":" + name, msg: "per-loop " + name + " on a repository receiver — batch it (Brandur N+1)"})
				return false
			})
			return true
		})
	})
	return out
}

// ----------------------------------------------------------------------------
// Test 91: TestArch_HTTPTimeoutsSetExplicit
// ----------------------------------------------------------------------------
//
// http.Server composite literals set ReadHeaderTimeout + ReadTimeout
// + WriteTimeout + IdleTimeout explicitly. Per Mat Ryer 2024 + Cloudflare
// canon: leaving these zero opens slowloris vectors.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_HTTPTimeoutsSetExplicit(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_HTTPTimeoutsSetExplicit", checkHTTPTimeoutsSetExplicit)
}

func checkHTTPTimeoutsSetExplicit(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	required := []string{"ReadHeaderTimeout", "ReadTimeout", "WriteTimeout", "IdleTimeout"}

	type violation struct {
		file    string
		line    int
		missing []string
	}
	var violations []violation

	// Scan cmd/* (composition root) + internal/ for http.Server composite literals.
	for _, root := range []string{filepath.Join(root, "cmd"), filepath.Join(root, "internal")} {
		fxaWalk(t, ext, root, false, func(path string, src []byte) {
			fset, f := parseFile(t, path, src)
			ast.Inspect(f, func(n ast.Node) bool {
				cl, ok := n.(*ast.CompositeLit)
				if !ok {
					return true
				}
				sel, ok := cl.Type.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				id, ok := sel.X.(*ast.Ident)
				if !ok || id.Name != "http" || sel.Sel.Name != "Server" {
					return true
				}
				present := map[string]bool{}
				for _, elt := range cl.Elts {
					kv, ok := elt.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					if k, ok := kv.Key.(*ast.Ident); ok {
						present[k.Name] = true
					}
				}
				var missing []string
				for _, r := range required {
					if !present[r] {
						missing = append(missing, r)
					}
				}
				if len(missing) > 0 {
					violations = append(violations, violation{
						file:    path,
						line:    fset.Position(cl.Pos()).Line,
						missing: missing,
					})
				}
				return true
			})
		})
	}

	for _, v := range violations {
		out = append(out, finding{key: fxaKey(root, v.file), msg: fmt.Sprintf("%s — missing: %v", v.file, v.missing)})
	}
	return out
}

// ----------------------------------------------------------------------------
// Test 92: TestArch_PgxpoolConfigBounded
// ----------------------------------------------------------------------------
//
// pgxpool.Config usage sets MaxConns, MinConns, MaxConnLifetime
// explicitly. Defaults are usually wrong for tenant workloads.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_PgxpoolConfigBounded(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_PgxpoolConfigBounded", checkPgxpoolConfigBounded)
}

func checkPgxpoolConfigBounded(t *testing.T, root, ext string) []finding {
	t.Helper()
	required := []string{"MaxConns", "MinConns", "MaxConnLifetime"}
	var out []finding
	for _, sub := range []string{"cmd", "internal/host", "internal"} {
		walkSources(t, root, sub, ext, false, func(rel string, src []byte) {
			text := string(src)
			// Cheap check: file must mention pgxpool.Config AND
			// reference each required setter (any of cfg.MaxConns =,
			// MaxConns: <literal>, etc.). Tighten the gate from "any
			// pgxpool mention" → "actually constructs / configures a
			// pool" to avoid false positives from helper files that
			// only reference pgxpool types in their godoc (e.g.
			// QueryTracer hooks that document where they get wired).
			if !strings.Contains(text, "pgxpool.Config") && !strings.Contains(text, "ParseConfig") {
				return
			}
			var missing []string
			for _, r := range required {
				if !strings.Contains(text, r) {
					missing = append(missing, r)
				}
			}
			if len(missing) > 0 {
				out = append(out, finding{key: rel, msg: "pgxpool config missing: " + strings.Join(missing, ", ")})
			}
		})
	}
	return out
}

// ----------------------------------------------------------------------------
// Test 93: TestArch_ListHandlersBoundedByPaginationShape
// ----------------------------------------------------------------------------
//
// REWRITTEN per Go canon. The prior shape ("every List handler MUST
// call ClampPageSize") was too narrow: handlers that delegate to a
// query returning `pagination.Page[T]` inherit the clamp from the
// query layer (where ClampPageSize fires once). Per ADR 0038 + GitHub
// REST API / Stripe API pagination canon: bounding is STRUCTURAL —
// every list-shaped response returns `Page[T]` (capped at server-side
// max) or is structurally bounded by domain invariant.
//
// Predicate — a handler is bounded if any of these hold:
//   - calls `ClampPageSize` directly
//   - references `Page[`, `pagination.Cursor`, `HasMore`, or
//     `NextCursor` (canonical paginated-response shape)
//   - delegates to a query handler whose name ends in `Paged.Handle`
//   - a domain-bounded read bounds its own answer: it clamps page_size
//     and answers has_more (no exemption list exists)
//
// Catches the real anti-pattern: a List handler returning a raw
// `[]T` slice without ANY bound (no cursor, no pagination shape, no
// domain invariant).
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_ListHandlersBoundedByPaginationShape(t *testing.T) {
	t.Parallel()

	runGate(t, "TestArch_ListHandlersBoundedByPaginationShape", func(t *testing.T, root, ext string) []finding {
		return checkListHandlersBounded(t, root, ext)
	})
}

// listHandlerDirRE is a module's query handlers and ports, the places a list handler lives.
var listHandlerDirRE = regexp.MustCompile(`^internal/([a-z]+)/(app/query|ports)/`)

// checkListHandlersBounded reports "<file>:<func>" for each List*, Search*, handleList* or
// handleSearch* function of a module's app/query or ports that shows no bound and is not in allow.
//
// A free function with no parameters is not a handler and is skipped: with no input it reads no
// request and no store (package singletons are banned by TestArch_NoPackageSingletons), so it can
// only build a fixed value: a module's list declarations, `ListSpecs()` (ADR 0089). A method is
// always checked: its receiver is an input (`func (s *server) handleListAll() http.HandlerFunc`
// reaches the store through `s`). Every real handler takes its dependencies or its request:
// `(log, app.Application)` factories, `(ctx, tenant, ...)` readers, a receiver.
func checkListHandlersBounded(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		if m := listHandlerDirRE.FindStringSubmatch(rel); m == nil || m[1] == "common" || m[1] == "architecture" {
			return
		}
		f := parseSource(t, rel, src)
		if f == nil {
			return
		}
		body := string(src)
		fileBoundsViaPage := strings.Contains(body, "Page[") || strings.Contains(body, "pagination.Cursor")
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil || (fd.Recv == nil && fd.Type.Params.NumFields() == 0) {
				continue
			}
			name := fd.Name.Name
			if !strings.HasPrefix(name, "List") && !strings.HasPrefix(name, "Search") &&
				!strings.HasPrefix(name, "handleList") && !strings.HasPrefix(name, "handleSearch") {
				continue
			}
			funcText := body[fd.Body.Pos()-1 : fd.Body.End()-1]
			if fileBoundsViaPage || strings.Contains(funcText, "ClampPageSize") ||
				strings.Contains(funcText, "Page[") || strings.Contains(funcText, "HasMore") ||
				strings.Contains(funcText, "NextCursor") || strings.Contains(funcText, "Paged.Handle") ||
				strings.Contains(funcText, "Page.Handle") {
				continue
			}
			out = append(out, finding{key: rel + ":" + name, msg: "List/Search handler returns unbounded results — wrap in pagination.Page[T], call ClampPageSize, or return a bounded page (ADR 0038 + GitHub REST / Stripe pagination canon)"})
		}
	})
	return out
}
