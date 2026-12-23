// gate_helpers_test.go — how a conformance gate of the 2026-12-12 plan runs (Task 0.4; strict since
// Task X5).
//
// A gate is a checker: it walks a tree and reports findings, each one a stable key (a
// repo-relative slash path, optionally ":" and a symbol; never a line number, so a fixture's
// lists do not churn when code moves). The gate runs the checker twice:
//
//   - against its negative fixture, testdata/negative/<TestArch_Name>/, a small tree that
//     mirrors the repo layout with sources named *.go.txt (so neither the Go tool nor the
//     other gates' walkers ever read them); the checker must report every key the fixture's
//     want.txt lists, and none its optional unwanted.txt lists (what the gate must allow);
//   - against the repo, where every finding fails.
//
// There is no ratchet, no known-findings file and no ceiling (Task X5): a gate the tree fails is
// fixed in the code. The fixture lists are the proof that a gate bites and what it must allow,
// never a list of tolerated repo findings.

package architecture_test

import (
	"bufio"
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// fixtureExt is the extension of a negative fixture's Go sources.
const fixtureExt = ".go.txt"

// finding is one violation a gate reports.
type finding struct {
	key string // stable: repo-relative slash path, optionally ":" + symbol
	msg string // why, for the failure message
}

// gateCheck walks the tree at root, reading Go sources whose names end in ext.
type gateCheck func(t *testing.T, root, ext string) []finding

// runGate proves the checker against its negative fixture, then fails on every finding it
// reports on the repo.
func runGate(t *testing.T, gate string, check gateCheck) {
	t.Helper()
	t.Run("negative_fixture_fails", func(t *testing.T) { assertFixtureFindings(t, gate, check) })
	failOnFindings(t, gate, check(t, repoRoot(t), ".go"))
}

// reporter is the part of *testing.T a gate reports through.
type reporter interface {
	Helper()
	Errorf(format string, args ...any)
	Logf(format string, args ...any)
}

// failOnFindings fails once for the gate and logs every finding, sorted by key. Nothing is
// tolerated: no list, file or count lets a repo finding pass.
func failOnFindings(t reporter, gate string, got []finding) {
	t.Helper()
	if len(got) == 0 {
		return
	}
	got = slices.Clone(got)
	slices.SortFunc(got, func(a, b finding) int { return strings.Compare(a.key, b.key) })
	t.Errorf("%s: %d violation(s); fix the code:", gate, len(got))
	for _, f := range got {
		t.Logf("  %s — %s", f.key, f.msg)
	}
}

// assertFixtureFindings proves check against its negative fixture, testdata/negative/<gate>: it reports
// something, every key want.txt lists, and none the optional unwanted.txt lists (what the gate must allow).
func assertFixtureFindings(t *testing.T, gate string, check gateCheck) {
	t.Helper()
	dir := fixtureRoot(t, gate)
	got := check(t, dir, fixtureExt)
	if len(got) == 0 {
		t.Fatalf("%s reports nothing against testdata/negative/%s: the gate cannot fail", gate, gate)
	}
	reported := map[string]bool{}
	for _, f := range got {
		reported[f.key] = true
	}
	for _, want := range fixtureLines(t, filepath.Join(dir, "want.txt")) {
		if !reported[want] {
			t.Errorf("%s misses the fixture violation %s (testdata/negative/%s/want.txt)", gate, want, gate)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "unwanted.txt")); err == nil {
		for _, ok := range fixtureLines(t, filepath.Join(dir, "unwanted.txt")) {
			if reported[ok] {
				t.Errorf("%s reports %s, which the fixture holds as allowed (testdata/negative/%s/unwanted.txt)", gate, ok, gate)
			}
		}
	}
}

// fixtureRoot returns testdata/negative/<gate>.
func fixtureRoot(t *testing.T, gate string) string {
	t.Helper()
	return filepath.Join(internalDir(t), "architecture", "testdata", "negative", gate)
}

// repoRel returns path (as a walk produced it) as a slash path relative to the repo root — the
// spelling every allowlist entry uses, so an entry and the unit its gate examined compare equal.
func repoRel(t *testing.T, path string) string {
	t.Helper()
	rel, err := filepath.Rel(repoRoot(t), path)
	if err != nil {
		t.Fatalf("rel %s: %v", path, err)
	}
	return filepath.ToSlash(rel)
}

// requireEntriesExamined fails for every allowlist entry the gate's own walk never produced.
// examined holds the keys that walk saw, spelled the way the allowlist spells them; an entry
// naming a unit the gate never examined exempts nothing, so it is stale and must go.
func requireEntriesExamined(t reporter, gate string, entries []string, examined map[string]bool) {
	t.Helper()
	var stale []string
	for _, e := range entries {
		if !examined[e] {
			stale = append(stale, e)
		}
	}
	if len(stale) == 0 {
		return
	}
	slices.Sort(stale)
	t.Errorf("%s: %d allowlist entry(ies) name a unit the gate never examined — they exempt nothing; remove them:", gate, len(stale))
	for _, s := range stale {
		t.Logf("  %s — listed but holds none: remove the entry", s)
	}
}

// requirePathsExist fails for every allowlist entry naming a path the repo does not hold. An
// entry whose path is gone exempts nothing: the gate is silently not looking at the unit it was
// written to excuse, and the exemption outlives the reason for it. Paths are repo-relative slash
// paths — a file for a file-shaped list, a directory for a package-shaped one — so an entry that
// a suffix match happens to accept ("identity/...") is rejected here in favour of its full path.
func requirePathsExist(t reporter, root, gate string, paths ...string) {
	t.Helper()
	var stale []string
	for _, p := range paths {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(p))); err != nil {
			stale = append(stale, p)
		}
	}
	if len(stale) == 0 {
		return
	}
	slices.Sort(stale)
	t.Errorf("%s: %d allowlist entry(ies) name a path the repo does not hold — they exempt nothing; remove them or correct the path:", gate, len(stale))
	for _, s := range stale {
		t.Logf("  %s — no such path", s)
	}
}

// TestRequireAllowlistHelpers_BothBite pins that both allowlist self-checks fail on a stale entry
// and pass on a live one, so neither can quietly stop checking.
func TestRequireAllowlistHelpers_BothBite(t *testing.T) {
	t.Parallel()
	root := repoRoot(t)

	var stalePaths recordingReporter
	requirePathsExist(&stalePaths, root, "TestArch_X", "internal/architecture/gate_helpers_test.go", "internal/common/email/gateway.go")
	if len(stalePaths.errors) != 1 || len(stalePaths.logs) != 1 {
		t.Fatalf("one missing path must fail once and log once; got errors %q, logs %q", stalePaths.errors, stalePaths.logs)
	}
	var livePaths recordingReporter
	requirePathsExist(&livePaths, root, "TestArch_X", "internal/architecture/gate_helpers_test.go")
	if len(livePaths.errors) != 0 {
		t.Fatalf("an existing path must pass; got %q", livePaths.errors)
	}

	var staleEntries recordingReporter
	requireEntriesExamined(&staleEntries, "TestArch_X", []string{"seen.go", "gone.go"}, map[string]bool{"seen.go": true})
	if len(staleEntries.errors) != 1 || len(staleEntries.logs) != 1 {
		t.Fatalf("one unexamined entry must fail once and log once; got errors %q, logs %q", staleEntries.errors, staleEntries.logs)
	}
	var liveEntries recordingReporter
	requireEntriesExamined(&liveEntries, "TestArch_X", []string{"seen.go"}, map[string]bool{"seen.go": true})
	if len(liveEntries.errors) != 0 {
		t.Fatalf("an examined entry must pass; got %q", liveEntries.errors)
	}
}

// fixtureLines returns the keys of one fixture list (want.txt, unwanted.txt). Blank lines and
// lines starting with '#' are skipped.
func fixtureLines(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var out []string
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		ln := strings.TrimSpace(sc.Text())
		if ln == "" || strings.HasPrefix(ln, "#") {
			continue
		}
		out = append(out, ln)
	}
	return out
}

// recordingReporter records what a gate reports, for the runner's own test.
type recordingReporter struct{ errors, logs []string }

func (*recordingReporter) Helper() {}
func (r *recordingReporter) Errorf(format string, _ ...any) {
	r.errors = append(r.errors, format)
}
func (r *recordingReporter) Logf(format string, _ ...any) { r.logs = append(r.logs, format) }

// TestFailOnFindings_EveryRepoFindingFails pins that the runner tolerates nothing: one finding
// fails the gate, whatever lies under testdata/, and a clean tree passes.
func TestFailOnFindings_EveryRepoFindingFails(t *testing.T) {
	t.Parallel()
	var rec recordingReporter
	failOnFindings(&rec, "TestArch_X", []finding{{key: "internal/orders/ports/http.go", msg: "m"}, {key: "cmd/api/a.go", msg: "m"}})
	if len(rec.errors) != 1 || len(rec.logs) != 2 {
		t.Fatalf("two findings must fail the gate once and log both; got errors %q, logs %q", rec.errors, rec.logs)
	}
	var one recordingReporter
	failOnFindings(&one, "TestArch_X", []finding{{key: "cmd/api/a.go", msg: "m"}})
	if len(one.errors) != 1 || len(one.logs) != 1 {
		t.Fatalf("a single finding must fail the gate; got errors %q, logs %q", one.errors, one.logs)
	}
	var clean recordingReporter
	failOnFindings(&clean, "TestArch_X", nil)
	if len(clean.errors) != 0 {
		t.Fatalf("no finding must pass; got %q", clean.errors)
	}
}

// walkSources calls fn for every source under root/sub whose name ends in ext, with rel the
// slash path from root and ext replaced by ".go". Test files are included when includeTests;
// generated files and integration-tagged production files are skipped; directories named
// testdata, vendor or starting with '.' are not entered. The tree is read once per (root,
// top directory, ext) and shared by every gate (sourceTree).
func walkSources(t *testing.T, root, sub, ext string, includeTests bool, fn func(rel string, src []byte)) {
	t.Helper()
	top, _, _ := strings.Cut(sub, "/")
	files, err := sourceTree(root, top, ext)
	if err != nil {
		t.Fatalf("walk %s: %v", filepath.Join(root, top), err)
	}
	prefix := sub + "/"
	for _, f := range files {
		if !strings.HasPrefix(f.rel, prefix) {
			continue
		}
		if sub == "internal" && !includeTests && compositionRootSource(f.rel) {
			continue
		}
		if !includeTests && strings.HasSuffix(f.rel, "_test.go") {
			continue
		}
		fn(f.rel, f.src)
	}
}

// sourceFile is one source of a walked tree.
type sourceFile struct {
	rel string
	src []byte
}

// treeKey names one walked tree.
type treeKey struct{ root, top, ext string }

// sourceTrees memoises each walked tree: the suite reads the same tree from dozens of gates in
// parallel, and nothing changes it while the suite runs.
var sourceTrees sync.Map // treeKey → func() ([]sourceFile, error)

// sourceTree returns every source under root/top whose name ends in ext, in lexical order,
// without generated files and integration-tagged production files; directories named testdata,
// vendor or starting with '.' below root/top are not entered. A missing root/top is empty.
func sourceTree(root, top, ext string) ([]sourceFile, error) {
	walk, _ := sourceTrees.LoadOrStore(treeKey{root, top, ext}, sync.OnceValues(func() ([]sourceFile, error) {
		return readSourceTree(root, top, ext)
	}))
	return walk.(func() ([]sourceFile, error))()
}

func readSourceTree(root, top, ext string) ([]sourceFile, error) {
	start := filepath.Join(root, filepath.FromSlash(top))
	if _, err := os.Stat(start); err != nil {
		return nil, nil
	}
	var out []sourceFile
	err := filepath.WalkDir(start, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if path != start && (name == "testdata" || name == "vendor" || strings.HasPrefix(name, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ext) {
			return nil
		}
		relPath, rerr := filepath.Rel(root, path)
		if rerr != nil {
			return rerr
		}
		rel := strings.TrimSuffix(filepath.ToSlash(relPath), ext) + ".go"
		src, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		head := string(src[:min(len(src), 4096)])
		if isGeneratedSource(src) {
			return nil
		}
		if !strings.HasSuffix(rel, "_test.go") && strings.Contains(head, "//go:build integration") {
			return nil
		}
		out = append(out, sourceFile{rel: rel, src: src})
		return nil
	})
	return out, err
}

// parsedSource is one parse, shared by every gate that reads the same source.
type parsedSource struct {
	f   *ast.File
	err error
}

// parsedSources memoises parseSource by the source's backing array (sourceTree hands every gate
// the same bytes). The gates only read the trees.
var parsedSources sync.Map // *byte → func() parsedSource

// parseSource parses one source for a gate; a parse error is reported and yields nil.
func parseSource(t *testing.T, rel string, src []byte) *ast.File {
	t.Helper()
	parse := func() parsedSource {
		f, err := parser.ParseFile(token.NewFileSet(), rel, src, parser.SkipObjectResolution|parser.ParseComments)
		return parsedSource{f, err}
	}
	p := parsedSource{}
	if len(src) == 0 {
		p = parse()
	} else {
		once, _ := parsedSources.LoadOrStore(&src[0], sync.OnceValue(parse))
		p = once.(func() parsedSource)()
	}
	if p.err != nil {
		t.Errorf("parse %s: %v", rel, p.err)
		return nil
	}
	return p.f
}

// importsByName maps each import's local name to its path (the last path element when the
// import is not renamed; dot and blank imports are left out).
func importsByName(f *ast.File) map[string]string {
	out := map[string]string{}
	for _, im := range f.Imports {
		p := strings.Trim(im.Path.Value, `"`)
		name := p[strings.LastIndex(p, "/")+1:]
		if im.Name != nil {
			name = im.Name.Name
		}
		if name == "_" || name == "." {
			continue
		}
		out[name] = p
	}
	return out
}

// importPaths returns the file's import paths.
func importPaths(f *ast.File) []string {
	out := make([]string, 0, len(f.Imports))
	for _, im := range f.Imports {
		out = append(out, strings.Trim(im.Path.Value, `"`))
	}
	return out
}

// goModule is this repo's module path.
const goModule = "github.com/leadkart/leadkart-go/"

// isStdlib reports whether an import path names a standard-library package.
func isStdlib(p string) bool {
	first, _, _ := strings.Cut(p, "/")
	return !strings.Contains(first, ".")
}

// internalModuleOf splits an internal import path into its module and the rest
// ("orders", "app/query"); ok is false for any other path.
func internalModuleOf(p string) (mod, rest string, ok bool) {
	tail, found := strings.CutPrefix(p, goModule+"internal/")
	if !found {
		return "", "", false
	}
	mod, rest, _ = strings.Cut(tail, "/")
	return mod, rest, true
}

// compositionRootSource reports whether rel is production wiring under internal/host: the composition
// root (it was cmd/api and cmd/internal before it became importable for the tests), which the gates on
// internal/ do not judge as a module. The test helpers in hosttest are judged like any package.
func compositionRootSource(rel string) bool {
	return strings.HasPrefix(rel, "internal/host/") && !strings.HasPrefix(rel, "internal/host/hosttest/")
}

// vacuous is the finding of a gate that examined nothing (n == 0): a scan over zero units
// passes whatever the tree holds, so it fails instead. what names the unit, for the message.
func vacuous(n int, what string) []finding {
	if n > 0 {
		return nil
	}
	return []finding{{key: "internal", msg: "the gate examined no " + what + ": it is scanning nothing"}}
}

// mustWalkGoFiles is walkGoFiles for a root that must exist and hold sources: a missing or
// empty root fails the test (walkGoFiles itself stays lenient for per-module roots a module
// may not have). It returns the number of files visited.
func mustWalkGoFiles(t *testing.T, root string, includeTests bool, fn func(path string, src []byte)) int {
	t.Helper()
	if _, err := os.Stat(root); err != nil {
		t.Errorf("walk root %s: %v: the gate would examine nothing", root, err)
		return 0
	}
	n := 0
	walkGoFiles(t, root, includeTests, func(path string, src []byte) {
		n++
		fn(path, src)
	})
	if n == 0 {
		t.Errorf("walk root %s holds no Go source: the gate would examine nothing", root)
	}
	return n
}
