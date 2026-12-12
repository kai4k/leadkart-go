// ratchet_test_helpers_test.go — the ratchet every conformance gate of the 2026-12-12 plan
// starts in (Task 0.4).
//
// A ratcheted gate is a checker: it walks a tree and reports findings, each one a stable key
// (a repo-relative slash path, optionally ":" and a symbol; never a line number, so an edit
// that moves code does not churn the list). The gate runs the checker twice:
//
//   - against its negative fixture, testdata/negative/<TestArch_Name>/, a small tree that
//     mirrors the repo layout with sources named *.go.txt (so neither the Go tool nor the
//     other gates' walkers ever read them); the checker must report every key the fixture's
//     want.txt lists, and none its optional unwanted.txt lists (what the gate must allow);
//   - against the repo, where a finding fails unless its key is listed in
//     testdata/ratchet/<TestArch_Name>/<module>.txt (module = "cmd", "common" or the
//     internal module's name).
//
// The lists only shrink: TestArch_RatchetEntriesAreLive fails on a line that no longer names
// a violation, so fixing one forces its line out in the same commit.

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
	"testing"
)

// fixtureExt is the extension of a negative fixture's Go sources.
const fixtureExt = ".go.txt"

// finding is one violation a ratcheted gate reports.
type finding struct {
	key string // stable: repo-relative slash path, optionally ":" + symbol
	msg string // why, for the failure message
}

// gateCheck walks the tree at root, reading Go sources whose names end in ext.
type gateCheck func(t *testing.T, root, ext string) []finding

// ratchetedGates lists every ratcheted gate by its test name. TestArch_RatchetEntriesAreLive
// re-runs each against the repo; a ratchet directory not named here fails.
func ratchetedGates() map[string]gateCheck {
	return map[string]gateCheck{
		"TestArch_BridgesImportOnlyQueriesAndPorts":     checkBridgesImportOnlyQueriesAndPorts,
		"TestArch_CmdHoldsNoSQL":                        checkCmdHoldsNoSQL,
		"TestArch_BridgesLiveInOnePackage":              checkBridgesLiveInOnePackage,
		"TestArch_CrossModuleWriteSeamsAreClosed":       checkCrossModuleWriteSeamsAreClosed,
		"TestArch_CommonPackagesAreClassified":          checkCommonPackagesAreClassified,
		"TestArch_KernelLeavesArePure":                  checkKernelLeavesArePure,
		"TestArch_PortsOnlyHelpersImportedFromPorts":    checkPortsOnlyHelpersImportedFromPorts,
		"TestArch_TDL_RepositoryGrammar":                checkRepositoryGrammar,
		"TestArch_NoActionDiscriminatorInEvents":        checkNoActionDiscriminatorInEvents,
		"TestArch_ImportableAggregatesRecordRegistered": checkImportableAggregatesRecordRegistered,
		"TestArch_QueryHandlersReadThroughReadModels":   checkQueryHandlersReadThroughReadModels,
		"TestArch_NoTimeNowInPorts":                     checkNoTimeNowInPorts,
		"TestArch_NoNilNowDefault":                      checkNoNilNowDefault,
		"TestArch_EveryDomainPackageHasTests":           checkEveryDomainPackageHasTests,
		"TestArch_EveryHandlerHasTestFile":              checkEveryHandlerHasTestFile,
		"TestArch_AppFilesUnder400Lines":                checkAppFilesUnder400Lines,
		"TestArch_NoInfoLogOnHandlerSuccessPath":        checkNoInfoLogOnHandlerSuccessPath,
	}
}

// runRatchetedGate proves the checker against its negative fixture, then holds the repo to
// the gate's ratchet.
func runRatchetedGate(t *testing.T, gate string, check gateCheck) {
	t.Helper()
	t.Run("negative_fixture_fails", func(t *testing.T) {
		dir := fixtureRoot(t, gate)
		got := check(t, dir, fixtureExt)
		if len(got) == 0 {
			t.Fatalf("%s reports nothing against testdata/negative/%s: the gate cannot fail", gate, gate)
		}
		reported := map[string]bool{}
		for _, f := range got {
			reported[f.key] = true
		}
		for _, want := range ratchetLines(t, filepath.Join(dir, "want.txt")) {
			if !reported[want] {
				t.Errorf("%s misses the fixture violation %s (testdata/negative/%s/want.txt)", gate, want, gate)
			}
		}
		if _, err := os.Stat(filepath.Join(dir, "unwanted.txt")); err == nil {
			for _, ok := range ratchetLines(t, filepath.Join(dir, "unwanted.txt")) {
				if reported[ok] {
					t.Errorf("%s reports %s, which the fixture holds as allowed (testdata/negative/%s/unwanted.txt)", gate, ok, gate)
				}
			}
		}
	})
	enforceRatchet(t, gate, check(t, repoRoot(t), ".go"))
}

// fixtureRoot returns testdata/negative/<gate>.
func fixtureRoot(t *testing.T, gate string) string {
	t.Helper()
	return filepath.Join(internalDir(t), "architecture", "testdata", "negative", gate)
}

// ratchetRoot returns testdata/ratchet.
func ratchetRoot(t *testing.T) string {
	t.Helper()
	return filepath.Join(internalDir(t), "architecture", "testdata", "ratchet")
}

// moduleOf names the ratchet file a key belongs to.
func moduleOf(key string) string {
	rel, _, _ := strings.Cut(key, ":")
	parts := strings.Split(rel, "/")
	switch {
	case parts[0] == "cmd":
		return "cmd"
	case parts[0] == "internal" && len(parts) > 1:
		return parts[1]
	default:
		return "root"
	}
}

// enforceRatchet fails on every finding whose key its module's ratchet file does not list.
func enforceRatchet(t *testing.T, gate string, got []finding) {
	t.Helper()
	allowed := loadRatchet(t, filepath.Join(ratchetRoot(t), gate))
	var fresh []finding
	for _, f := range got {
		if !allowed[moduleOf(f.key)][f.key] {
			fresh = append(fresh, f)
		}
	}
	if len(fresh) == 0 {
		return
	}
	slices.SortFunc(fresh, func(a, b finding) int { return strings.Compare(a.key, b.key) })
	t.Errorf("%s: %d new violation(s); the ratchet only shrinks (testdata/ratchet/%s/<module>.txt), fix the code:", gate, len(fresh), gate)
	for _, f := range fresh {
		t.Logf("  %s — %s", f.key, f.msg)
	}
}

// loadRatchet reads testdata/ratchet/<gate>/<module>.txt into module → key set. Blank lines
// and lines starting with '#' are skipped. A missing directory is an empty ratchet.
func loadRatchet(t *testing.T, dir string) map[string]map[string]bool {
	t.Helper()
	out := map[string]map[string]bool{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".txt") {
			continue
		}
		mod := strings.TrimSuffix(e.Name(), ".txt")
		out[mod] = map[string]bool{}
		for _, k := range ratchetLines(t, filepath.Join(dir, e.Name())) {
			out[mod][k] = true
		}
	}
	return out
}

// ratchetLines returns the keys of one ratchet file.
func ratchetLines(t *testing.T, path string) []string {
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

// staleRatchetEntries returns every problem with the ratchet tree at root: a directory that
// names no ratcheted gate, a file whose lines belong to another module, an empty file, and a
// line that no longer names a finding.
func staleRatchetEntries(t *testing.T, root string, current func(gate string) ([]finding, bool)) []string {
	t.Helper()
	var bad []string
	gates, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	for _, g := range gates {
		if !g.IsDir() {
			bad = append(bad, g.Name()+": not a gate directory")
			continue
		}
		got, ok := current(g.Name())
		if !ok {
			bad = append(bad, g.Name()+": names no ratcheted gate")
			continue
		}
		live := map[string]bool{}
		for _, f := range got {
			live[f.key] = true
		}
		files, _ := os.ReadDir(filepath.Join(root, g.Name()))
		for _, f := range files {
			mod := strings.TrimSuffix(f.Name(), ".txt")
			keys := ratchetLines(t, filepath.Join(root, g.Name(), f.Name()))
			if len(keys) == 0 {
				bad = append(bad, g.Name()+"/"+f.Name()+": empty; delete the file")
			}
			for _, k := range keys {
				switch {
				case moduleOf(k) != mod:
					bad = append(bad, g.Name()+"/"+f.Name()+": "+k+" belongs in "+moduleOf(k)+".txt")
				case !live[k]:
					bad = append(bad, g.Name()+"/"+f.Name()+": "+k+" no longer violates; delete the line")
				}
			}
		}
	}
	slices.Sort(bad)
	return bad
}

// TestArch_RatchetEntriesAreLive fails on a ratchet line that no longer names a violation, on
// a ratchet file that holds another module's keys, and on a directory that names no gate.
func TestArch_RatchetEntriesAreLive(t *testing.T) {
	t.Parallel()
	gates := ratchetedGates()

	t.Run("negative_fixture_fails", func(t *testing.T) {
		root := filepath.Join(fixtureRoot(t, "TestArch_RatchetEntriesAreLive"), "ratchet")
		bad := staleRatchetEntries(t, root, func(gate string) ([]finding, bool) {
			_, ok := gates[gate]
			return nil, ok
		})
		if len(bad) == 0 {
			t.Error("a stale fixture ratchet line went unreported")
		}
	})

	repo := repoRoot(t)
	bad := staleRatchetEntries(t, ratchetRoot(t), func(gate string) ([]finding, bool) {
		check, ok := gates[gate]
		if !ok {
			return nil, false
		}
		return check(t, repo, ".go"), true
	})
	for _, b := range bad {
		t.Errorf("testdata/ratchet/%s", b)
	}
}

// walkSources calls fn for every source under root/sub whose name ends in ext, with rel the
// slash path from root and ext replaced by ".go". Test files are included when includeTests;
// generated files and integration-tagged production files are skipped; directories named
// testdata, vendor or starting with '.' are not entered.
func walkSources(t *testing.T, root, sub, ext string, includeTests bool, fn func(rel string, src []byte)) {
	t.Helper()
	start := filepath.Join(root, filepath.FromSlash(sub))
	if _, err := os.Stat(start); err != nil {
		return
	}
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
		if !includeTests && strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		src, rerr := os.ReadFile(path)
		if rerr != nil {
			t.Errorf("read %s: %v", path, rerr)
			return nil
		}
		head := string(src[:min(len(src), 4096)])
		if strings.Contains(head, "Code generated") && strings.Contains(head, "DO NOT EDIT") {
			return nil
		}
		if !strings.HasSuffix(rel, "_test.go") && strings.Contains(head, "//go:build integration") {
			return nil
		}
		fn(rel, src)
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", start, err)
	}
}

// parseSource parses one source for a gate; a parse error is reported and yields nil.
func parseSource(t *testing.T, rel string, src []byte) *ast.File {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), rel, src, parser.SkipObjectResolution)
	if err != nil {
		t.Errorf("parse %s: %v", rel, err)
		return nil
	}
	return f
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
