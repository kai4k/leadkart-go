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
//     alike). A name holding `*` is a pattern and must match at least
//     one test (`*` anywhere, as a glob). There is no escape: the
//     history of a removed test lives outside the section.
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
	// adrTestNameRE matches a test name, or a glob of test names (`*` anywhere, path.Match semantics).
	adrTestNameRE = regexp.MustCompile(`\bTest[A-Z0-9_][A-Za-z0-9_*]*`)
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

// testResolves reports whether ref names a test, or, holding a `*`, matches at least one as a glob
// (path.Match: `*` anywhere, so `TestE2E_*Saga_*` needs a Saga test, not just any e2e test).
func testResolves(ref string, tests map[string]bool) bool {
	if !strings.Contains(ref, "*") {
		return tests[ref]
	}
	for name := range tests {
		if ok, _ := path.Match(ref, name); ok {
			return true
		}
	}
	return false
}

// discoverTestNames returns every `func Test…` declared in a source named *_test + ext under root's
// internal/, cmd/, scripts/ and test/ (build tags ignored: an integration or e2e test counts).
func discoverTestNames(t *testing.T, root, ext string) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for _, sub := range []string{"internal", "cmd", "scripts", "test"} {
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
// fixture directory exists at
// internal/architecture/testdata/negative/<test_name>/ OR the test's
// godoc carries the explicit opt-out marker
// `// arch-test:no-negative-fixture (<rationale>)`.
//
// A fixture directory must hold a real fixture (any file but *.md, so a
// PLACEHOLDER.md does not count), and the gate must actually use it: its
// body has to call runGate, assertFixtureFindings or fixtureRoot. A gate
// that opts out with `arch-test:no-negative-fixture` must give a
// rationale of at least a few words. `runGate` is what proves the gate
// bites: it fails unless the gate reports the keys in want.txt.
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
//   - For each, look up a real file in `testdata/negative/<name>/` that
//     the test body uses, OR a godoc `arch-test:no-negative-fixture`
//     with a rationale.
//   - List violations; fail with the closure plan in the message.
//
// The runtime side (re-invoking the test against the fixture) is the
// next escalation; static catalog presence is the load-bearing first
// gate that closes the skip per the user's "fix all" directive.
func TestMeta_EveryFitnessFunctionHasNegativeFixture(t *testing.T) {
	t.Parallel()

	archDir := filepath.Join(internalDir(t), "architecture")
	// `\w+`, not `[A-Z]\w*`: a rule named for an HTTP status
	// (TestArch_429ResponseHasRetryAfter) is still a TestArch_* the catalog
	// must cover, and a narrower class let it escape the check entirely.
	declRE := regexp.MustCompile(`(?m)^func\s+(TestArch_\w+)\s*\(`)
	// Per-test godoc opt-out marker — appears anywhere within the
	// docblock preceding the func decl.
	optOutRE := regexp.MustCompile(`arch-test:no-negative-fixture`)

	// A fixture counts only when the gate runs it: runGate / assertFixtureFindings / fixtureRoot
	// in the test's own body, so a stray want.txt that no test reads proves nothing.
	gateUseRE := regexp.MustCompile(`\b(runGate|assertFixtureFindings|fixtureRoot)\(`)
	// The text after the marker, through the end of the godoc, with comment punctuation removed.
	reasonRE := regexp.MustCompile(`(?m)^\s*//|[\s—\-.:()]+`)

	type entry struct {
		name      string
		optOut    bool
		hasReason bool
		usesGate  bool
	}

	entries := map[string]*entry{}
	walkGoFiles(t, archDir, true, func(_ string, src []byte) {
		text := string(src)
		for _, m := range declRE.FindAllStringSubmatchIndex(text, -1) {
			name := text[m[2]:m[3]]
			if _, exists := entries[name]; exists {
				continue
			}
			// Godoc window: 800 chars before the decl is enough to
			// capture the // comment block immediately preceding.
			godoc := text[max(m[0]-800, 0):m[0]]
			body := text[m[0]:]
			if end := strings.Index(body, "\n}\n"); end >= 0 {
				body = body[:end]
			}
			e := &entry{name: name, usesGate: gateUseRE.MatchString(body)}
			if loc := optOutRE.FindStringIndex(godoc); loc != nil {
				e.optOut = true
				e.hasReason = len(reasonRE.ReplaceAllString(godoc[loc[1]:], "")) >= 12
			}
			entries[name] = e
		}
	})

	if len(entries) == 0 {
		t.Fatal("no TestArch_* functions discovered — meta-test broken")
	}

	// Pass 2: a fixture directory must hold a real fixture (want.txt or a *.go.txt source,
	// not PLACEHOLDER.md) AND the test must run it.
	negativeRoot := filepath.Join(archDir, "testdata", "negative")
	dirs, err := os.ReadDir(negativeRoot)
	if err != nil {
		t.Fatalf("read %s: %v", negativeRoot, err)
	}
	real := map[string]bool{}
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		walkFilesByExt(t, filepath.Join(negativeRoot, d.Name()), "", func(path string, _ []byte) {
			// want.txt / *.go.txt, or the in-test fixtures of the two bespoke gates (golden.txt, *_test.go); a .md is a stub.
			if b := filepath.Base(path); !strings.HasSuffix(b, ".md") {
				real[d.Name()] = true
			}
		})
	}

	var missing, unused, bare []string
	for _, e := range entries {
		switch {
		case e.optOut && !e.hasReason:
			bare = append(bare, e.name)
		case e.optOut:
		case !real[e.name]:
			missing = append(missing, e.name)
		case !e.usesGate:
			unused = append(unused, e.name)
		}
	}
	for _, l := range [][]string{missing, unused, bare} {
		slices.Sort(l)
	}
	t.Logf("negative-fixture catalog: %d TestArch_*, %d with a real fixture", len(entries), len(real))
	for _, n := range missing {
		t.Errorf("%s has no real negative fixture (want.txt or *.go.txt under testdata/negative/%s/; a PLACEHOLDER.md proves nothing) — add one and run it with runGate, OR add `// arch-test:no-negative-fixture (rationale)` to the godoc", n, n)
	}
	for _, n := range unused {
		t.Errorf("%s has a fixture but its body never calls runGate/assertFixtureFindings/fixtureRoot — the fixture is dead; run it", n)
	}
	for _, n := range bare {
		t.Errorf("%s carries `arch-test:no-negative-fixture` with no rationale — say why in the godoc", n)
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
	runGate(t, "TestArch_ADRsHaveFrontmatter", checkADRsHaveFrontmatter)
}

func checkADRsHaveFrontmatter(t *testing.T, root, ext string) []finding {
	t.Helper()
	dir := filepath.Join(root, "docs", "adr")
	entries, err := readDirSafe(dir)
	if err != nil {
		return []finding{{key: "docs/adr", msg: "docs/adr/ not present: " + err.Error() + " â€” the ADR tree is committed; an absent tree is the violation, not a reason to pass"}}
	}
	var out []finding
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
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
			out = append(out, finding{key: "docs/adr/" + e.Name() + ":Status", msg: e.Name() + ": no **Status:**"})
		}
		if !strings.Contains(body, "**Date:**") {
			out = append(out, finding{key: "docs/adr/" + e.Name() + ":Date", msg: e.Name() + ": no **Date:**"})
		}
	}
	return out
}

// ============================================================================
// Principle L — CGO + build determinism (3 tests added per the comprehensive
// catalog brief). ADR 0024 distroless static fit.
// ============================================================================

// ----------------------------------------------------------------------------
// L1: TestArch_DockerfileGoVersionMatchesGoMod
// ----------------------------------------------------------------------------
//
// Per ADR 0024 — project ships via Chainguard distroless static. The image
// toolchain is pinned in docker/Dockerfile by `ARG GO_VERSION`, which names the
// `golang:${GO_VERSION}-alpine` build stage.
//
// Test contract: that pin must agree with `go.mod`'s `go X.Y` line (Stripe
// canon — every artifact in the build chain pins to one toolchain version), at
// major.minor. A Dockerfile building 1.26 while go.mod asks for 1.27 fails only
// at the first `go build` inside the image, which is after the unit run.
//
// arch-test:no-negative-fixture — the assertion target is the shipping
// docker/Dockerfile; the inline mismatch path is the negative case.
func TestArch_DockerfileGoVersionMatchesGoMod(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_DockerfileGoVersionMatchesGoMod", checkDockerfileGoVersionMatchesGoMod)
}

func checkDockerfileGoVersionMatchesGoMod(t *testing.T, root, ext string) []finding {
	t.Helper()
	const key = "docker/Dockerfile"
	src, err := readFileBytes(filepath.Join(root, "docker", "Dockerfile"))
	if err != nil {
		return []finding{{key: key, msg: "read docker/Dockerfile: " + err.Error() + " â€” the image build lives here; an absent file means the toolchain pin cannot be checked"}}
	}
	dockerM := regexp.MustCompile(`(?m)^ARG\s+GO_VERSION=(\d+\.\d+)`).FindStringSubmatch(string(src))
	if dockerM == nil {
		return []finding{{key: key, msg: "docker/Dockerfile declares no `ARG GO_VERSION=<major>.<minor>` â€” the image toolchain must be pinned (ADR 0024)"}}
	}

	gomodSrc, err := readFileBytes(filepath.Join(root, "go.mod"))
	if err != nil {
		return []finding{{key: "go.mod", msg: "read go.mod: " + err.Error()}}
	}
	gomodM := regexp.MustCompile(`(?m)^go\s+(\d+\.\d+)`).FindStringSubmatch(string(gomodSrc))
	if gomodM == nil {
		return []finding{{key: "go.mod", msg: "go.mod declares no `go <major>.<minor>` directive"}}
	}

	if dockerM[1] != gomodM[1] {
		return []finding{{key: key, msg: "docker/Dockerfile GO_VERSION " + dockerM[1] + " != go.mod go version " + gomodM[1] + " â€” every artifact in the build chain pins to one toolchain (ADR 0024)"}}
	}
	return nil
}

// ----------------------------------------------------------------------------
// L2: TestArch_LdFlagsTrimpathInTaskfile
// ----------------------------------------------------------------------------
//
// Taskfile.yml's `go build` line MUST declare `-trimpath` plus `-ldflags`
// (the `-s -w` strip) for reproducible, smallest-footprint binaries
// (ADR 0024 — distroless). A build line without them is the violation; the
// assertions are anchored to the build line so a comment that merely mentions
// the flags cannot satisfy them.
func TestArch_LdFlagsTrimpathInTaskfile(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_LdFlagsTrimpathInTaskfile", checkLdFlagsTrimpathInTaskfile)
}

func checkLdFlagsTrimpathInTaskfile(t *testing.T, root, ext string) []finding {
	t.Helper()
	src, err := readFileBytes(filepath.Join(root, "Taskfile.yml"))
	if err != nil {
		return []finding{{key: "Taskfile.yml", msg: "read Taskfile.yml: " + err.Error()}}
	}
	body := string(src)
	buildLine := `(?m)^\s*-?\s*go\s+(?:build|install)\b.*`
	var out []finding
	if !regexp.MustCompile(buildLine + `-trimpath\b`).MatchString(body) {
		out = append(out, finding{key: "Taskfile.yml:trimpath", msg: "Taskfile.yml MUST declare `-trimpath` on its `go build` line (ADR 0024: reproducible binaries). An absent flag is the violation, not a reason to pass."})
	}
	if !regexp.MustCompile(buildLine + `-ldflags`).MatchString(body) {
		out = append(out, finding{key: "Taskfile.yml:ldflags", msg: "Taskfile.yml MUST declare `-ldflags` (`-s -w`) on its `go build` line (ADR 0024: distroless ships the smallest footprint)."})
	}
	return out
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
	runGate(t, "TestArch_NoCgoBuildTags", checkNoCgoBuildTags)
}

func checkNoCgoBuildTags(t *testing.T, root, ext string) []finding {
	t.Helper()
	var out []finding
	internalRoot := filepath.Join(root, "internal")

	fxaWalk(t, ext, internalRoot, false, func(path string, src []byte) {
		head := string(src)
		if len(head) > 256 {
			head = head[:256]
		}
		if strings.Contains(head, "//go:build cgo") ||
			strings.Contains(head, "// +build cgo") {
			out = append(out, finding{key: fxaKey(root, path), msg: pathToSlash(path)})
		}
	})
	return out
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
	runGate(t, "TestArch_PRMigrationHasUpAndDown", checkPRMigrationHasUpAndDown)
}

func checkPRMigrationHasUpAndDown(t *testing.T, root, _ string) []finding {
	t.Helper()
	var out []finding
	for _, m := range loadMigrationsIn(t, filepath.Join(root, "migrations")) {
		key := migrationKey(m.path)
		if !strings.Contains(m.text, "-- +goose Up") && !strings.Contains(m.text, "--+goose Up") {
			out = append(out, finding{key: key + ":up", msg: "missing -- +goose Up"})
		}
		if !strings.Contains(m.text, "-- +goose Down") && !strings.Contains(m.text, "--+goose Down") {
			out = append(out, finding{key: key + ":down", msg: "missing -- +goose Down"})
		}
	}
	return out
}

// min returns the lesser of two ints. Go 1.21+ has builtin min/max;
// kept here for clarity at the call site.
func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
