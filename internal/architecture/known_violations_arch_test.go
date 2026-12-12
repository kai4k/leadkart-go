// known_violations_arch_test.go — M5, design §4.11: KNOWN_VIOLATIONS.md records the relaxations the
// code holds, and the record is generated from the code, not kept by hand.

package architecture_test

import (
	"os"
	"path/filepath"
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
