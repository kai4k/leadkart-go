// known_violations_arch_test.go — M5, design §4.11: KNOWN_VIOLATIONS.md records the relaxations the
// code holds, and the record is generated from the code, not kept by hand.

package architecture_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/scripts/archrelaxations/relaxations"
)

// TestArch_KnownViolationsMatchesTheCode fails while the generated table of KNOWN_VIOLATIONS.md
// differs from the allowlists declared in internal/architecture/*_test.go through
// `// arch-relaxation:` comments. Fix it with `go run ./scripts/archrelaxations -w`.
func TestArch_KnownViolationsMatchesTheCode(t *testing.T) {
	t.Parallel()

	t.Run("negative_fixture_fails", func(t *testing.T) {
		dir := fixtureRoot(t, "TestArch_KnownViolationsMatchesTheCode")
		src, err := os.ReadFile(filepath.Join(dir, "gate.go.txt"))
		require.NoError(t, err)
		rows, err := relaxations.CollectSource("gate_test.go", src)
		require.NoError(t, err)
		doc, err := os.ReadFile(filepath.Join(dir, "KNOWN_VIOLATIONS.md"))
		require.NoError(t, err)
		next, err := relaxations.Splice(string(doc), relaxations.Render(rows))
		require.NoError(t, err)
		require.NotEqual(t, string(doc), next, "the gate cannot see a stale table")
	})

	archDir := filepath.Join(internalDir(t), "architecture")
	rows, err := relaxations.Collect(archDir)
	require.NoError(t, err)
	require.NotEmpty(t, rows, "no arch-relaxation comment found: the convention is broken")
	path := filepath.Join(archDir, "KNOWN_VIOLATIONS.md")
	doc, err := os.ReadFile(path) //nolint:gosec // the suite's own document
	require.NoError(t, err)
	require.NoError(t, relaxations.InOwnSection(string(doc), "Relaxations"), "the generated table must sit in its own section")
	want, err := relaxations.Splice(string(doc), relaxations.Render(rows))
	require.NoError(t, err)
	require.Equal(t, want, string(doc), "KNOWN_VIOLATIONS.md is stale: run `go run ./scripts/archrelaxations -w`")
}

// ----------------------------------------------------------------------------
// TestArch_KnownViolationsCountsMatchTheCode
// ----------------------------------------------------------------------------
//
// KNOWN_VIOLATIONS.md opens with two count sentences: how many tests this
// suite holds, and how its negative fixtures divide between live ones and
// stubs. Both rotted once — the file claimed "230 tests total" while the
// package held 346 — because nothing read them. This gate reads them, so a
// count that drifts fails the suite with the number to paste.
//
// Scope: this suite's own document and sources, so the walk stays inside
// internal/architecture.
func TestArch_KnownViolationsCountsMatchTheCode(t *testing.T) {
	t.Parallel()
	runGate(t, "TestArch_KnownViolationsCountsMatchTheCode", checkKnownViolationsCounts)
}

const knownViolationsPath = "internal/architecture/KNOWN_VIOLATIONS.md"

// countNames names the seven counts the two sentences state, in the order they
// state them: the first sentence states the first four, the second the rest.
var countNames = []string{"tests", "arch", "meta", "support", "dirs", "live", "stubs"}

// The sentences themselves, each anchored at a line start so nothing wrapped or
// quoted elsewhere in the file can match. Backticks are stripped before
// matching, which keeps the patterns readable.
var (
	suiteCountsSentence = regexp.MustCompile(
		`(?m)^\*\*([0-9]+) top-level tests in this package: ([0-9]+) TestArch_\*, ([0-9]+) TestMeta_\*, ([0-9]+) supporting\.\*\*`)
	fixtureCountsSentence = regexp.MustCompile(
		`(?m)^\*\*Negative-fixture catalog[^0-9]*([0-9]+) directories under testdata/negative/: ([0-9]+) live, ([0-9]+) stubs\.\*\*`)
	// topLevelTestRE matches what `go test -list '^(Test|Example|Fuzz)'` lists.
	// It is deliberately not meta_arch_test.go's testFuncRE, which reads the
	// names the fixture catalog cares about rather than every listed test.
	topLevelTestRE = regexp.MustCompile(`(?m)^func (Test|Example|Fuzz)[A-Za-z0-9_]*\(`)
	archFuncRE     = regexp.MustCompile(`(?m)^func TestArch_`)
	metaFuncRE     = regexp.MustCompile(`(?m)^func TestMeta_`)
	// TestMain is a test binary's entry point, not a test: `go test -list` does
	// not list it, so it is subtracted rather than counted.
	testMainRE = regexp.MustCompile(`(?m)^func TestMain\(`)
)

func checkKnownViolationsCounts(t *testing.T, root, ext string) []finding {
	t.Helper()
	src, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(knownViolationsPath)))
	if err != nil {
		t.Fatalf("%s: %v", knownViolationsPath, err)
	}
	stated, ok := statedCounts(string(src))
	if !ok {
		return []finding{{key: knownViolationsPath + ":sentences", msg: "the two count sentences are missing or reworded; keep each on one line so this gate can read it"}}
	}
	actual := measuredCounts(t, root, ext)
	var out []finding
	for _, name := range countNames {
		if stated[name] != strconv.Itoa(actual[name]) {
			out = append(out, finding{key: knownViolationsPath + ":" + name, msg: "the document states " + name + "=" + stated[name] + "; the suite holds " + strconv.Itoa(actual[name])})
		}
	}
	return out
}

// statedCounts reads the numbers out of the document's two count sentences.
func statedCounts(doc string) (map[string]string, bool) {
	flat := strings.ReplaceAll(doc, "`", "")
	suite := suiteCountsSentence.FindStringSubmatch(flat)
	fixture := fixtureCountsSentence.FindStringSubmatch(flat)
	if suite == nil || fixture == nil {
		return nil, false
	}
	out := map[string]string{}
	for i, name := range countNames[:4] {
		out[name] = suite[i+1]
	}
	for i, name := range countNames[4:] {
		out[name] = fixture[i+1]
	}
	return out, true
}

// measuredCounts re-derives the seven numbers from the tree under root.
func measuredCounts(t *testing.T, root, ext string) map[string]int {
	t.Helper()
	var tests, arch, meta, examined int
	walkSources(t, root, "internal/architecture", ext, true, func(rel string, src []byte) {
		if !strings.HasSuffix(rel, "_test.go") {
			return
		}
		examined++
		tests += len(topLevelTestRE.FindAll(src, -1)) - len(testMainRE.FindAll(src, -1))
		arch += len(archFuncRE.FindAll(src, -1))
		meta += len(metaFuncRE.FindAll(src, -1))
	})
	if examined == 0 {
		t.Fatalf("walked no test file under internal/architecture — the scope moved; a gate that reads nothing passes nothing")
	}

	// A fixture directory is a stub when PLACEHOLDER.md is all it holds, and
	// live otherwise — the document defines the two that way, so a directory
	// holding PLACEHOLDER.md beside real fixtures counts as live, matching the
	// document rather than being counted either way.
	var dirs, live, stubs int
	negative := filepath.Join(root, "internal", "architecture", "testdata", "negative")
	entries, err := os.ReadDir(negative)
	if err != nil {
		t.Fatalf("%s: %v", filepath.ToSlash(filepath.Join("internal/architecture/testdata/negative")), err)
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dirs++
		kids, err := os.ReadDir(filepath.Join(negative, e.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		switch {
		case len(kids) == 1 && kids[0].Name() == "PLACEHOLDER.md":
			stubs++
		default:
			live++
		}
	}
	return map[string]int{
		"tests": tests, "arch": arch, "meta": meta, "support": tests - arch - meta,
		"dirs": dirs, "live": live, "stubs": stubs,
	}
}
