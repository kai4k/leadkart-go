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
	"sync"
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
		"TestArch_CommonPackagesAreClassified":          checkCommonPackagesAreClassified,
		"TestArch_KernelLeavesArePure":                  checkKernelLeavesArePure,
		"TestArch_PortsOnlyHelpersImportedFromPorts":    checkPortsOnlyHelpersImportedFromPorts,
		"TestArch_TDL_RepositoryGrammar":                checkRepositoryGrammar,
		"TestArch_NoActionDiscriminatorInEvents":        checkNoActionDiscriminatorInEvents,
		"TestArch_ImportableAggregatesRecordRegistered": checkImportableAggregatesRecordRegistered,
		"TestArch_CatalogueIsForTheSchemaGateOnly":      checkCatalogueIsForTheSchemaGateOnly,
		"TestArch_EventTypesLiveInIntegrationEvents":    checkEventTypesLiveInIntegrationEvents,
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
	t.Run("negative_fixture_fails", func(t *testing.T) { assertFixtureFindings(t, gate, check) })
	enforceRatchet(t, gate, repoFindings(t, gate, check))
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
}

// repoFindingsByGate memoises each gate's findings on the repo: the gate and
// TestArch_RatchetEntriesAreLive both need them, and nothing changes the tree while the suite runs.
var repoFindingsByGate sync.Map // gate → func() []finding

// repoFindings runs check on the repo once per gate; the first caller reports its errors.
func repoFindings(t *testing.T, gate string, check gateCheck) []finding {
	t.Helper()
	root := repoRoot(t)
	once, _ := repoFindingsByGate.LoadOrStore(gate, sync.OnceValue(func() []finding { return check(t, root, ".go") }))
	return once.(func() []finding)()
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
// names no ratcheted gate, a file whose lines belong to another module, an empty file, a file
// that names no owner, and a line that no longer names a finding.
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
			if !hasOwnerLine(t, filepath.Join(root, g.Name(), f.Name())) {
				bad = append(bad, g.Name()+"/"+f.Name()+": no \"# Owner\" line naming the task that empties it")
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
// a ratchet file that holds another module's keys, on a ratchet file with no owner, and on a directory that names no gate.
func TestArch_RatchetEntriesAreLive(t *testing.T) {
	t.Parallel()
	gates := ratchetedGates()

	t.Run("negative_fixture_fails", func(t *testing.T) {
		root := filepath.Join(fixtureRoot(t, "TestArch_RatchetEntriesAreLive"), "ratchet")
		bad := staleRatchetEntries(t, root, func(gate string) ([]finding, bool) {
			_, ok := gates[gate]
			return nil, ok
		})
		for _, want := range []string{
			"TestArch_NoSuchGate: names no ratcheted gate",
			"TestArch_NoTimeNowInPorts/orders.txt: internal/orders/ports/gone.go no longer violates; delete the line",
			"TestArch_NoTimeNowInPorts/orders.txt: internal/tasks/ports/http.go belongs in tasks.txt",
			"TestArch_NoTimeNowInPorts/orders.txt: no \"# Owner\" line naming the task that empties it",
		} {
			if !slices.Contains(bad, want) {
				t.Errorf("the fixture ratchet does not report %q; got %q", want, bad)
			}
		}
		for _, b := range bad {
			if strings.HasPrefix(b, "TestArch_NoTimeNowInPorts/tasks.txt: no ") {
				t.Errorf("a file with an owner line is reported as ownerless: %q", b)
			}
		}
	})

	bad := staleRatchetEntries(t, ratchetRoot(t), func(gate string) ([]finding, bool) {
		check, ok := gates[gate]
		if !ok {
			return nil, false
		}
		return repoFindings(t, gate, check), true
	})
	for _, b := range bad {
		t.Errorf("testdata/ratchet/%s", b)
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
		if strings.Contains(head, "Code generated") && strings.Contains(head, "DO NOT EDIT") {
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
		f, err := parser.ParseFile(token.NewFileSet(), rel, src, parser.SkipObjectResolution)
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

// hasOwnerLine reports whether a ratchet file names the plan task that empties it, on a
// comment line starting "# Owner".
func hasOwnerLine(t *testing.T, path string) bool {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	for ln := range strings.Lines(string(raw)) {
		if strings.HasPrefix(strings.TrimSpace(ln), "# Owner") {
			return true
		}
	}
	return false
}
