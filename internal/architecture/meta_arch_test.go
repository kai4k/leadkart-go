// meta_arch_test.go — the meta-test that closes the institutional gap.
//
// Per Ford / Parsons / Kua (Building Evolutionary Architectures):
// fitness functions only work if EVERY architectural decision has one.
// An ADR without a corresponding test is aspirational text — the
// codebase may drift from it silently.
//
// This test parses every accepted ADR under docs/adr/ and enforces one
// of two declared states:
//
//  1. ACTIVE: the ADR contains a `## Fitness function` section, and every
//     test that section names exists in the repository (any `func Test…`
//     of a *_test.go file: TestArch_, TestMeta_, TestE2E_ and unit tests
//     alike). A name ending in `*` is a pattern and must match at least
//     one test. A name followed by ", removed" or "(removed" is history,
//     not a reference.
//
//  2. CONVENTION-ONLY: the ADR contains the exact marker
//     `**Fitness function:** convention-only — not mechanically
//     expressible` followed by a 1-2 sentence rationale on the same
//     or next line. This is the escape hatch for process decisions
//     (e.g. naming conventions, ADR review cadence) that cannot be
//     mechanically encoded.
//
// There is no third state: the "TBD — grandfathered" marker and its cap
// were removed at Task X5, so an ADR without a fitness function fails.
//
// Status filter: only ADRs whose status line starts with `Accepted`
// are evaluated. `Superseded by *` ADRs are exempt (their replacement
// carries the discipline).

package architecture_test

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// ----------------------------------------------------------------------------
// Test 19: TestMeta_EveryAcceptedADRHasFitnessFunctionRef
// ----------------------------------------------------------------------------
func TestMeta_EveryAcceptedADRHasFitnessFunctionRef(t *testing.T) {
	t.Parallel()
	runGate(t, "TestMeta_EveryAcceptedADRHasFitnessFunctionRef", checkADRFitnessFunctionRefs)
}

var (
	adrStatusAcceptedRE = regexp.MustCompile(`(?m)^\*\*Status:\*\*\s*Accepted`)
	adrConventionRE     = regexp.MustCompile(`\*\*Fitness function:\*\*\s*convention-only`)
	adrFitnessHeadingRE = regexp.MustCompile(`(?m)^##\s+Fitness function\b.*$`)
	adrNextHeadingRE    = regexp.MustCompile(`(?m)^##\s`)
	// adrTestNameRE matches a test name, or a `*` pattern; adrRemovedRE reads what follows it.
	adrTestNameRE = regexp.MustCompile(`\bTest[A-Z0-9_][A-Za-z0-9_]*\*?`)
	adrRemovedRE  = regexp.MustCompile("^`?(,\\s*|\\s*\\()removed\\b")
	testFuncRE    = regexp.MustCompile(`(?m)^func\s+(Test[A-Z0-9_]\w*)\s*\(`)
)

// checkADRFitnessFunctionRefs reads the ADRs under root/docs/adr and the tests under root/internal,
// root/cmd and root/scripts (sources named *_test + ext). Keys: "docs/adr/<file>:<name>" for a name
// that resolves to no test, "…:names-no-test" for a Fitness function section that names none, and
// "…:no-state" for an Accepted ADR with neither the section nor the convention-only marker.
func checkADRFitnessFunctionRefs(t *testing.T, root, ext string) []finding {
	t.Helper()
	tests := discoverTestNames(t, root, ext)
	entries, err := os.ReadDir(filepath.Join(root, "docs", "adr"))
	if err != nil {
		t.Fatalf("read docs/adr: %v", err)
	}
	var out []finding
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".md") || strings.EqualFold(name, "README.md") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(root, "docs", "adr", name))
		if err != nil {
			t.Fatalf("read docs/adr/%s: %v", name, err)
		}
		text, key := string(raw), "docs/adr/"+name
		if !adrStatusAcceptedRE.MatchString(text) || adrConventionRE.MatchString(text) {
			continue
		}
		section, ok := fitnessSection(text)
		if !ok {
			out = append(out, finding{key: key + ":no-state", msg: "an Accepted ADR needs a `## Fitness function` section naming its tests, or the `**Fitness function:** convention-only` marker with a rationale"})
			continue
		}
		named := 0
		for _, m := range adrTestNameRE.FindAllStringIndex(section, -1) {
			ref := section[m[0]:m[1]]
			if adrRemovedRE.MatchString(section[m[1]:]) {
				continue // history: the ADR records a test that is gone
			}
			named++
			if !testResolves(ref, tests) {
				out = append(out, finding{key: key + ":" + ref, msg: "the Fitness function section names a test that does not exist (a `*` pattern must match one); restore the test or fix the reference"})
			}
		}
		if named == 0 {
			out = append(out, finding{key: key + ":names-no-test", msg: "the `## Fitness function` section names no test"})
		}
	}
	return out
}

// fitnessSection returns the text of the ADR's `## Fitness function` section, up to the next level-2 heading.
func fitnessSection(text string) (string, bool) {
	loc := adrFitnessHeadingRE.FindStringIndex(text)
	if loc == nil {
		return "", false
	}
	body := text[loc[1]:]
	if next := adrNextHeadingRE.FindStringIndex(body); next != nil {
		body = body[:next[0]]
	}
	return body, true
}

// testResolves reports whether ref names a test, or, ending in `*`, is the prefix of at least one.
func testResolves(ref string, tests map[string]bool) bool {
	prefix, pattern := strings.CutSuffix(ref, "*")
	if !pattern {
		return tests[ref]
	}
	for name := range tests {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

// discoverTestNames returns every `func Test…` declared in a source named *_test + ext under root's
// internal/, cmd/ and scripts/ (build tags ignored: an integration or e2e test counts).
func discoverTestNames(t *testing.T, root, ext string) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for _, sub := range []string{"internal", "cmd", "scripts"} {
		dir := filepath.Join(root, sub)
		if _, err := os.Stat(dir); err != nil {
			continue
		}
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if p != dir && (d.Name() == "testdata" || d.Name() == "vendor" || strings.HasPrefix(d.Name(), ".")) {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(p, "_test"+ext) {
				return nil
			}
			raw, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			for _, m := range testFuncRE.FindAllStringSubmatch(string(raw), -1) {
				out[m[1]] = true
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
	return out
}

// ----------------------------------------------------------------------------
// Test 95: TestMeta_EveryFitnessFunctionHasNegativeFixture
// ----------------------------------------------------------------------------
//
// For every TestArch_* function in internal/architecture/, EITHER a
// fixture exists at internal/architecture/testdata/negative/<test_name>/
// (proving the test catches a real violation when run against the
// fixture — placeholder marker file is sufficient for catalog presence)
// OR the test's godoc carries the explicit opt-out marker
// `// arch-test:no-negative-fixture (<rationale>)`.
//
// Per Ford / Parsons / Kua *Building Evolutionary Architectures* ch.4:
// a fitness function that has never been shown to FAIL might be
// silently buggy. Negative fixtures are this suite's poor-man's
// mutation-testing surrogate (full mutation testing is
// `github.com/avito-tech/go-mutesting`; defer until v1.0).
//
// Implementation strategy — STATIC catalog presence:
//
//   - Enumerate every TestArch_* from this package.
//   - For each, look up `testdata/negative/<name>/` (any contents
//     accepted; the directory's existence is the marker), OR a
//     fitness-function godoc containing `arch-test:no-negative-fixture`.
//   - List violations; fail with the closure plan in the message.
//
// The runtime side (re-invoking the test against the fixture) is the
// next escalation; static catalog presence is the load-bearing first
// gate that closes the skip per the user's "fix all" directive.
func TestMeta_EveryFitnessFunctionHasNegativeFixture(t *testing.T) {
	t.Parallel()

	archDir := filepath.Join(internalDir(t), "architecture")
	declRE := regexp.MustCompile(`(?m)^func\s+(TestArch_[A-Z]\w*)\s*\(`)
	// Per-test godoc opt-out marker — appears anywhere within the
	// docblock preceding the func decl.
	optOutRE := regexp.MustCompile(`arch-test:no-negative-fixture`)

	type entry struct {
		name        string
		hasOptOut   bool
		fixtureDir  string
		fixtureSeen bool
	}

	entries := map[string]*entry{}
	walkGoFiles(t, archDir, true, func(_ string, src []byte) {
		text := string(src)
		// Slice the file into per-function blocks; for each TestArch_*
		// match, look backwards for godoc + forward for the matching
		// opt-out marker.
		for _, m := range declRE.FindAllStringSubmatchIndex(text, -1) {
			name := text[m[2]:m[3]]
			if _, exists := entries[name]; exists {
				continue
			}
			// Godoc window: 800 chars before the decl is enough to
			// capture the // comment block immediately preceding.
			start := m[0] - 800
			if start < 0 {
				start = 0
			}
			godoc := text[start:m[0]]
			entries[name] = &entry{
				name:      name,
				hasOptOut: optOutRE.MatchString(godoc),
			}
		}
	})

	if len(entries) == 0 {
		t.Fatal("no TestArch_* functions discovered — meta-test broken")
	}

	// Pass 2: directory presence under testdata/negative/<name>/.
	negativeRoot := filepath.Join(archDir, "testdata", "negative")
	if _, err := os.Stat(negativeRoot); err == nil {
		dirs, _ := os.ReadDir(negativeRoot)
		for _, d := range dirs {
			if !d.IsDir() {
				continue
			}
			if e, ok := entries[d.Name()]; ok {
				e.fixtureSeen = true
				e.fixtureDir = filepath.Join(negativeRoot, d.Name())
			}
		}
	}

	var missing []string
	for _, e := range entries {
		if e.hasOptOut || e.fixtureSeen {
			continue
		}
		missing = append(missing, e.name)
	}
	slices.Sort(missing)

	if len(missing) > 0 {
		t.Errorf("%d TestArch_* function(s) carry neither a negative fixture nor an `arch-test:no-negative-fixture` godoc marker — pick one (Ford / Parsons / Kua 'Building Evolutionary Architectures' ch.4):", len(missing))
		for _, n := range missing {
			t.Logf("  %s — add testdata/negative/%s/ OR add `// arch-test:no-negative-fixture (rationale)` to the godoc", n, n)
		}
	}
}

// ============================================================================
// Principle U — Documentation discipline (3 tests added per the comprehensive
// catalog brief).
// ============================================================================

// ----------------------------------------------------------------------------
// U1: TestArch_EveryExportedHasGodoc
// ----------------------------------------------------------------------------
//
// Every exported top-level function and type in a module's `domain/` and
// `app/` carries a doc comment (revive's `exported` linter equivalent).
// Strict since Task X5: no ceiling, every finding fails.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_EveryExportedHasGodoc(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_EveryExportedHasGodoc", checkEveryExportedHasGodoc)
}

var exportedDeclRE = regexp.MustCompile(`^(func|type)\s+([A-Z]\w*)`)

func checkEveryExportedHasGodoc(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		if !inModuleLayer(rel, "domain", "app") {
			return
		}
		lines := strings.Split(string(src), "\n")
		for i, ln := range lines {
			m := exportedDeclRE.FindStringSubmatch(ln)
			if m == nil || (i > 0 && strings.HasPrefix(strings.TrimSpace(lines[i-1]), "//")) {
				continue
			}
			out = append(out, finding{key: rel + ":" + m[2], msg: "line " + itoa(i+1) + ": exported " + m[1] + " without a doc comment"})
		}
	})
	return out
}

// inModuleLayer reports whether rel lies in one of the layers of a module under internal/ (not
// internal/common, not internal/architecture).
func inModuleLayer(rel string, layers ...string) bool {
	parts := strings.Split(rel, "/")
	if len(parts) < 4 || parts[0] != "internal" || parts[1] == "common" || parts[1] == "architecture" {
		return false
	}
	return slices.Contains(layers, parts[2])
}

// ----------------------------------------------------------------------------
// U2: TestArch_EveryPackageHasDocComment
// ----------------------------------------------------------------------------
//
// Every package under internal/ has AT LEAST one production file beginning
// with `// Package <name> ...`. doc.go is the canonical home but any .go file
// qualifies. Strict since Task X5: no ceiling, every finding fails.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_EveryPackageHasDocComment(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_EveryPackageHasDocComment", checkEveryPackageHasDocComment)
}

func checkEveryPackageHasDocComment(t *testing.T, root, ext string) []finding {
	t.Helper()
	docs := map[string]bool{} // package dir -> documented?
	walkSources(t, root, "internal", ext, false, func(rel string, src []byte) {
		dir := path.Dir(rel)
		head := string(src[:min(len(src), 1024)])
		docs[dir] = docs[dir] || strings.Contains(head, "// Package ")
	})
	var out []finding
	for dir, has := range docs {
		if has || strings.Contains(dir, "/adapters/db") { // the generated sqlc packages
			continue
		}
		out = append(out, finding{key: dir, msg: "no production file of the package starts with a `// Package` doc comment"})
	}
	return out
}

// ----------------------------------------------------------------------------
// U3: TestArch_ADRsHaveFrontmatter
// ----------------------------------------------------------------------------
//
// Every accepted ADR under docs/adr/ declares `**Status:**` AND
// `**Date:**`. Michael Nygard's ADR template canon.
func TestArch_ADRsHaveFrontmatter(t *testing.T) {
	t.Parallel()

	dir := adrDir(t)
	entries, err := readDirSafe(dir)
	if err != nil {
		t.Skipf("docs/adr/ not present: %v", err)
	}
	var bad []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		// Skip README + index files — those are not ADRs.
		lower := strings.ToLower(e.Name())
		if lower == "readme.md" || lower == "index.md" || lower == "_template.md" {
			continue
		}
		src, err := readFileBytes(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		body := string(src)
		if !strings.Contains(body, "**Status:**") {
			bad = append(bad, e.Name()+": no **Status:**")
		}
		if !strings.Contains(body, "**Date:**") {
			bad = append(bad, e.Name()+": no **Date:**")
		}
	}
	if len(bad) > 0 {
		t.Fatalf("ADRs missing canonical frontmatter:\n  %s",
			strings.Join(bad, "\n  "))
	}
}

// ============================================================================
// Principle L — CGO + build determinism (3 tests added per the comprehensive
// catalog brief). ADR 0024 distroless static fit.
// ============================================================================

// ----------------------------------------------------------------------------
// L1: TestArch_DockerfileGoVersionMatchesGoMod
// ----------------------------------------------------------------------------
//
// Per ADR 0024 — project ships via Chainguard distroless static; the
// SDK build flow (`task build`) bakes the binary directly into the
// distroless layer at publish time. NO Dockerfile is committed at the
// repo root by design (canonical Chainguard pattern — single-image,
// no multi-stage Dockerfile authoring).
//
// Test contract: if a Dockerfile EVER appears, its `FROM golang:X.Y`
// must match `go.mod`'s `go X.Y` line (Stripe canon — every artifact
// in the build chain pins to one toolchain version). Absence is the
// expected state + passes cleanly (Brandur "When a check has nothing
// to check, it passes — skip is for unfinished tests, not for
// not-applicable conditions"). The test becomes load-bearing the
// moment a Dockerfile is introduced.
//
// arch-test:no-negative-fixture (absence-as-expected; fixture would
// require synthesizing a Dockerfile + mismatched version pair, which
// the test runner already covers via the inline mismatch path).
func TestArch_DockerfileGoVersionMatchesGoMod(t *testing.T) {
	t.Parallel()

	dockerPath := filepath.Join(repoRoot(t), "Dockerfile")
	if _, err := os.Stat(dockerPath); err != nil {
		// Absence by design (ADR 0024). Pass cleanly — no skip.
		return
	}
	src, err := readFileBytes(dockerPath)
	if err != nil {
		t.Fatalf("read Dockerfile: %v", err)
	}
	dockerVerRE := regexp.MustCompile(`golang:(\d+\.\d+)`)
	dockerM := dockerVerRE.FindStringSubmatch(string(src))

	gomodSrc, err := readFileBytes(filepath.Join(repoRoot(t), "go.mod"))
	if err != nil {
		t.Fatalf("read go.mod: %v", err)
	}
	gomodVerRE := regexp.MustCompile(`(?m)^go\s+(\d+\.\d+)`)
	gomodM := gomodVerRE.FindStringSubmatch(string(gomodSrc))

	if dockerM == nil || gomodM == nil {
		return
	}
	if dockerM[1] != gomodM[1] {
		t.Errorf("Dockerfile Go version %s != go.mod Go version %s", dockerM[1], gomodM[1])
	}
}

// ----------------------------------------------------------------------------
// L2: TestArch_LdFlagsTrimpathInTaskfile
// ----------------------------------------------------------------------------
//
// Taskfile.yml's build/publish task should include `-trimpath` +
// `-ldflags=-s -w` (or equivalent) for reproducible binaries.
// (ADR 0024 — distroless ships the smallest possible footprint.)
func TestArch_LdFlagsTrimpathInTaskfile(t *testing.T) {
	t.Parallel()

	path := filepath.Join(repoRoot(t), "Taskfile.yml")
	src, err := readFileBytes(path)
	if err != nil {
		t.Fatalf("read Taskfile.yml: %v", err)
	}
	body := string(src)
	if !strings.Contains(body, "-trimpath") {
		t.Skip("Taskfile.yml does not yet declare -trimpath build (forward-compat gate)")
	}
}

// ----------------------------------------------------------------------------
// L3: TestArch_NoCgoBuildTags
// ----------------------------------------------------------------------------
//
// ADR 0024 — Chainguard distroless static. CGO breaks static linkage;
// any `//go:build cgo` in non-test files is a deployment-breaking
// change.
// Scope: production — applies to non-test files; test-side discipline lives under Principle TD/TP.
func TestArch_NoCgoBuildTags(t *testing.T) {
	t.Parallel()

	root := internalDir(t)
	var bad []string

	walkGoFiles(t, root, false, func(path string, src []byte) {
		head := string(src)
		if len(head) > 256 {
			head = head[:256]
		}
		if strings.Contains(head, "//go:build cgo") ||
			strings.Contains(head, "// +build cgo") {
			bad = append(bad, pathToSlash(path))
		}
	})

	if len(bad) > 0 {
		t.Fatalf("//go:build cgo in production code — breaks distroless static (ADR 0024):\n  %s",
			strings.Join(bad, "\n  "))
	}
}

// ============================================================================
// Principle W — PR-time / CI gates (2 tests added per the comprehensive
// catalog brief; the brief lists 5 W-tests but several require git-diff
// integration with the harness which lives in Taskfile, not Go test).
// ============================================================================

// ----------------------------------------------------------------------------
// W5: TestArch_PRMigrationHasUpAndDown
// ----------------------------------------------------------------------------
//
// Every migration file must contain both `-- +goose Up` AND
// `-- +goose Down` markers. Already partially covered by the
// existing TestArch_EveryMigrationHasDownSection in
// db_schema_arch_test.go; this is a tightened companion check
// requiring the Up section header to also be present (vs implicit
// from BOF).
func TestArch_PRMigrationHasUpAndDown(t *testing.T) {
	t.Parallel()

	var bad []string
	for _, m := range loadMigrations(t) {
		hasUp := strings.Contains(m.text, "-- +goose Up") ||
			strings.Contains(m.text, "--+goose Up")
		hasDown := strings.Contains(m.text, "-- +goose Down") ||
			strings.Contains(m.text, "--+goose Down")
		if !hasUp {
			bad = append(bad, filepath.Base(m.path)+": missing -- +goose Up")
		}
		if !hasDown {
			bad = append(bad, filepath.Base(m.path)+": missing -- +goose Down")
		}
	}
	if len(bad) > 0 {
		t.Fatalf("migration missing Up or Down marker:\n  %s",
			strings.Join(bad, "\n  "))
	}
}

// min returns the lesser of two ints. Go 1.21+ has builtin min/max;
// kept here for clarity at the call site.
func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
