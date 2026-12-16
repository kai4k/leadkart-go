// actions_pinned_arch_test.go — every third-party GitHub Action runs at a reviewed commit.
//
// A tag can be moved by whoever controls the action's repository, so a workflow that names a
// third-party action by tag runs whatever that tag points at on the day (the tj-actions/changed-files
// compromise of March 2025). Pinning to the full commit SHA, with the release in a comment for the
// reader and for Dependabot, freezes the code; GitHub's own actions/* may stay on their major tags.

package architecture_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// usesLine is one `uses:` entry: the reference and its trailing comment, if any.
var usesLine = regexp.MustCompile(`^\s*(?:-\s+)?uses:\s*['"]?([^'"\s#]+)['"]?\s*(?:#\s*(.*))?$`)

// pinnedRef is owner/repo[/path]@<40-hex commit SHA>; releaseComment names the version it is.
var (
	pinnedRef      = regexp.MustCompile(`^[\w.-]+/[\w.-]+(?:/[\w./-]+)?@[0-9a-f]{40}$`)
	releaseComment = regexp.MustCompile(`^v\d+(?:\.\d+)*\b`)
)

// unpinnedActions returns the `uses:` references in a workflow or action file that name a
// third-party action other than by a full commit SHA with its release in a comment.
func unpinnedActions(body string) []string {
	var bad []string
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		m := usesLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		ref, comment := m[1], strings.TrimSpace(m[2])
		if strings.HasPrefix(ref, "./") || strings.HasPrefix(ref, "actions/") {
			continue
		}
		if !pinnedRef.MatchString(ref) || !releaseComment.MatchString(comment) {
			bad = append(bad, strings.TrimSpace(line))
		}
	}
	return bad
}

// TestArch_ThirdPartyActionsArePinnedToACommit reads every workflow and composite action under .github.
//
// arch-test:no-negative-fixture — the refused shapes are pinned in-file by
// TestArch_ThirdPartyActionsArePinnedToACommit_Fixture on unpinnedActions.
func TestArch_ThirdPartyActionsArePinnedToACommit(t *testing.T) {
	t.Parallel()
	root := filepath.Join(repoRoot(t), ".github")
	files := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if ext := filepath.Ext(path); ext != ".yml" && ext != ".yaml" {
			return nil
		}
		body, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		files++
		for _, line := range unpinnedActions(string(body)) {
			rel, _ := filepath.Rel(repoRoot(t), path)
			t.Errorf("%s: %q names a third-party action by tag; pin the full commit SHA with the release in a comment (`uses: owner/repo@<sha> # vX.Y.Z`)", filepath.ToSlash(rel), line)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk .github: %v", err)
	}
	if files == 0 {
		t.Fatal("no workflow found under .github: the check reads nothing")
	}
}

// TestArch_ThirdPartyActionsArePinnedToACommit_Fixture is the negative fixture: the shapes the check
// must refuse and the ones it must let through.
//
// arch-test:no-negative-fixture — this test is itself the negative fixture.
func TestArch_ThirdPartyActionsArePinnedToACommit_Fixture(t *testing.T) {
	t.Parallel()
	body := strings.Join([]string{
		"      - uses: actions/checkout@v7",
		"      - uses: ./.github/actions/go-setup",
		"    uses: ./.github/workflows/_lint.yml",
		"      - uses: docker/login-action@8aa5831fb8d48d8f76594c7ddde61ae58019f550 # v4.8.0",
		"      - uses: github/codeql-action/upload-sarif@536ab0cf61cdc964bbc218ac93b5274e7c297b2c # v4.39.7",
		"      # uses: dorny/paths-filter@v4 (a comment is not a step)",
		"      - uses: dorny/paths-filter@v4",
		"      - uses: 'golangci/golangci-lint-action@v9'",
		"        uses: docker/login-action@8aa5831fb8d48d8f76594c7ddde61ae58019f550",
		"      - uses: docker/login-action@8aa5831 # v4.8.0",
		"      - uses: github/codeql-action/upload-sarif@v4",
	}, "\n")
	want := []string{
		"- uses: dorny/paths-filter@v4",
		"- uses: 'golangci/golangci-lint-action@v9'",
		"uses: docker/login-action@8aa5831fb8d48d8f76594c7ddde61ae58019f550",
		"- uses: docker/login-action@8aa5831 # v4.8.0",
		"- uses: github/codeql-action/upload-sarif@v4",
	}
	if got := unpinnedActions(body); !slices.Equal(got, want) {
		t.Fatalf("unpinnedActions:\n got %q\nwant %q", got, want)
	}
}
