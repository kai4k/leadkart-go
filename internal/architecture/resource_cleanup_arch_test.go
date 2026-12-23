// resource_cleanup_arch_test.go — Principle G: Resource cleanup discipline.
//
// File handles, DB connections, HTTP response bodies, pgx rows, txs —
// every Acquire/Open MUST pair with a Release/Close. Long-running
// services accumulate leaks silently until OOM or pool exhaustion.
//
// Cited canon:
//   - Cheney "Practical Go" (defer patterns)
//   - Brandur "go-database/sql Done Right" + pgx README
//   - Go stdlib docs — net/http Response.Body
//   - Brad Fitzpatrick — "errgroup" canonical talks

package architecture_test

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// ----------------------------------------------------------------------------
// G1: TestArch_DeferCloseAfterOpen
// ----------------------------------------------------------------------------
//
// File / connection / response-body opens must be followed within
// 3 lines by `defer X.Close()`. Generic pattern check; covers
// os.Open / os.Create / http.Get response bodies / file.OpenFile.
//
// Allow-list: tests that explicitly close-and-check err (`if err :=
// f.Close(); err != nil`) on the same line are fine.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_DeferCloseAfterOpen(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_DeferCloseAfterOpen", checkDeferCloseAfterOpen)
}

func checkDeferCloseAfterOpen(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	openRE := regexp.MustCompile(`(\w+),\s*(?:err\s*:?=|_\s*:?=)\s*os\.(?:Open|Create|OpenFile)\(`)
	base := filepath.Join(root, "internal")

	fxaWalk(t, ext, base, false, func(path string, src []byte) {
		body := string(src)
		lines := strings.Split(body, "\n")
		for i, ln := range lines {
			m := openRE.FindStringSubmatch(ln)
			if m == nil {
				continue
			}
			handle := m[1]
			deferRE := regexp.MustCompile(`defer\s+` + regexp.QuoteMeta(handle) + `\.Close\(\)`)
			found := false
			for j := i; j < len(lines) && j < i+8; j++ {
				if deferRE.MatchString(lines[j]) {
					found = true
					break
				}
			}
			if !found {
				out = append(out, finding{fxaKey(root, path), pathToSlash(path) + ":" + itoa(i+1) + " os.Open/Create without defer Close() within 8 lines"})
			}
		}
	})

	return out
}

// ----------------------------------------------------------------------------
// G2: TestArch_RowsCloseErrorChecked
// ----------------------------------------------------------------------------
//
// `rows.Close()` is the second-most-forgotten cleanup site (after
// http.Response.Body). pgx rows returned from Query MUST be closed;
// the `defer rows.Close()` idiom is mandatory.
//
// Predicate: every `Query(`-returning assignment (pgx pattern
// `rows, err := <something>.Query(`) must be followed within 5
// lines by `defer rows.Close()` (or the assignment is to `_`).
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_RowsCloseErrorChecked(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_RowsCloseErrorChecked", checkRowsCloseErrorChecked)
}

func checkRowsCloseErrorChecked(t *testing.T, root, ext string) []finding {
	t.Helper()

	queryRE := regexp.MustCompile(`(\w+),\s*err\s*:?=\s*\w+\.Query\(`)
	var out []finding

	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		if strings.Contains(rel, "/adapters/db/") {
			return // sqlc-generated; uses its own DBTX shape
		}
		body := string(src)
		lines := strings.Split(body, "\n")
		for i, ln := range lines {
			m := queryRE.FindStringSubmatch(ln)
			if m == nil {
				continue
			}
			handle := m[1]
			if handle == "_" {
				continue
			}
			deferRE := regexp.MustCompile(`defer\s+` + regexp.QuoteMeta(handle) + `\.Close\(\)`)
			found := false
			for j := i; j < len(lines) && j < i+6; j++ {
				if deferRE.MatchString(lines[j]) {
					found = true
					break
				}
			}
			if !found {
				out = append(out, finding{key: rel, msg: "line " + itoa(i+1) + ": .Query(...) without defer rows.Close() within 6 lines"})
			}
		}
	})

	return out
}

// ----------------------------------------------------------------------------
// G3: TestArch_TxRollbackInErrorPath
// ----------------------------------------------------------------------------
//
// Manual `tx.Begin()` outside the Transactor wrapper MUST have
// `defer tx.Rollback()` as the immediate follow-up. Rollback after
// Commit is a no-op; rollback without Commit cleans up. This is the
// canonical Go idiom (database/sql + pgx README).
//
// Predicate: lines matching `<x>, err := <y>.Begin*(...)` followed
// within 5 lines by `defer <x>.Rollback(ctx)`.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_TxRollbackInErrorPath(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_TxRollbackInErrorPath", checkTxRollbackInErrorPath)
}

func checkTxRollbackInErrorPath(t *testing.T, root, ext string) []finding {
	t.Helper()

	beginRE := regexp.MustCompile(`(\w+),\s*err\s*:?=\s*\w+\.Begin(?:Tx)?\(`)
	var out []finding

	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		// The Transactor substrate is allowed to manage its own
		// rollback explicitly (commit-or-rollback branch).
		if strings.Contains(rel, "/common/pg/") {
			return
		}
		body := string(src)
		lines := strings.Split(body, "\n")
		for i, ln := range lines {
			m := beginRE.FindStringSubmatch(ln)
			if m == nil {
				continue
			}
			tx := m[1]
			deferRE := regexp.MustCompile(`defer\s+` + regexp.QuoteMeta(tx) + `\.Rollback\(`)
			found := false
			for j := i; j < len(lines) && j < i+6; j++ {
				if deferRE.MatchString(lines[j]) {
					found = true
					break
				}
			}
			if !found {
				out = append(out, finding{key: rel, msg: "line " + itoa(i+1) + ": manual Begin without defer Rollback within 6 lines"})
			}
		}
	})

	return out
}

// ----------------------------------------------------------------------------
// G4: TestArch_NoLeakedFileHandles
// ----------------------------------------------------------------------------
//
// `os.OpenFile` (with explicit flags) is the canonical file-open;
// stricter cousin of G1. Predicate: every os.OpenFile-returned
// handle has a defer Close.
//
// Already partially covered by G1 (which detects Open + Create +
// OpenFile under the same regex). G4 narrows to OpenFile with
// non-default flags (write-mode) since those tend to hold the lock
// longer.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_NoLeakedFileHandles(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoLeakedFileHandles", checkNoLeakedFileHandles)
}

func checkNoLeakedFileHandles(t *testing.T, root, ext string) []finding {
	t.Helper()

	writeOpenRE := regexp.MustCompile(`(\w+),\s*err\s*:?=\s*os\.OpenFile\(.*O_(?:WRONLY|RDWR|CREATE|APPEND)`)
	var out []finding

	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		body := string(src)
		lines := strings.Split(body, "\n")
		for i, ln := range lines {
			m := writeOpenRE.FindStringSubmatch(ln)
			if m == nil {
				continue
			}
			handle := m[1]
			deferRE := regexp.MustCompile(`defer\s+` + regexp.QuoteMeta(handle) + `\.Close\(\)`)
			found := false
			for j := i; j < len(lines) && j < i+8; j++ {
				if deferRE.MatchString(lines[j]) {
					found = true
					break
				}
			}
			if !found {
				out = append(out, finding{key: rel, msg: "line " + itoa(i+1) + ": os.OpenFile (write mode) without defer Close"})
			}
		}
	})

	return out
}

// ----------------------------------------------------------------------------
// G5: TestArch_NoSyncOnceLeaksGoroutines
// ----------------------------------------------------------------------------
//
// `sync.Once.Do(fn)` bodies that spawn goroutines without an explicit
// shutdown path leak forever (the Once never re-runs). Predicate:
// any `\.Do\(func\b` body must NOT contain `go func` or `go <call>`
// unless explicitly marked.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_NoSyncOnceLeaksGoroutines(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_NoSyncOnceLeaksGoroutines", checkNoSyncOnceLeaksGoroutines)
}

func checkNoSyncOnceLeaksGoroutines(t *testing.T, root, ext string) []finding {
	t.Helper()

	doceRE := regexp.MustCompile(`\.Do\(\s*func\s*\(\s*\)`)
	var out []finding

	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		body := string(src)
		idx := doceRE.FindAllStringIndex(body, -1)
		for _, loc := range idx {
			// Slice ~400 chars forward as the once-body window.
			end := loc[1] + 400
			if end > len(body) {
				end = len(body)
			}
			window := body[loc[1]:end]
			if strings.Contains(window, "go func") || strings.Contains(window, "\tgo ") {
				if !strings.Contains(window, "arch-test:once-spawns-goroutine") {
					out = append(out, finding{key: rel, msg: "line " + itoa(lineNumberAt(body, loc[0])) + ": sync.Once.Do body spawns a goroutine"})
				}
			}
		}
	})

	return out
}

// (compile-anchor for filepath import)
var _ = filepath.Join
