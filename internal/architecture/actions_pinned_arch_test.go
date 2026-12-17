// actions_pinned_arch_test.go — every third-party GitHub Action runs at a reviewed commit.
//
// A tag can be moved by whoever controls the action's repository, so a workflow that names a
// third-party action by tag runs whatever that tag points at on the day (the tj-actions/changed-files
// compromise of March 2025). Pinning to the full commit SHA, with the release in a comment for the
// reader and for Dependabot, freezes the code; a container action (`docker://`) is fixed by its sha256
// digest the same way. GitHub's own actions/* may stay on their major tags.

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

// usesEntry is one `uses:` entry, block style (`- uses: x`) or flow style (`{ uses: x, with: … }`);
// lineComment is the comment that ends a line (a `#` after whitespace).
var (
	usesEntry   = regexp.MustCompile(`(?:^|[\s{,\[])uses:\s*['"]?([^'"\s,}\]#]+)`)
	lineComment = regexp.MustCompile(`\s#\s*(.*)$`)
)

// pinnedRef is owner/repo[/path]@<40-hex commit SHA>, and releaseComment names the version it is;
// pinnedImage is a container action fixed by its sha256 digest (a tag can be pushed again).
var (
	pinnedRef      = regexp.MustCompile(`^[\w.-]+/[\w.-]+(?:/[\w./-]+)?@[0-9a-f]{40}$`)
	releaseComment = regexp.MustCompile(`^v\d+(?:\.\d+)*\b`)
	pinnedImage    = regexp.MustCompile(`^docker://[^@\s]+@sha256:[0-9a-f]{64}$`)
)

// unpinnedActions returns the `uses:` references in a workflow or action file that name a
// third-party action other than by a full commit SHA with its release in a comment, or a container
// image other than by its sha256 digest.
func unpinnedActions(body string) []string {
	var bad []string
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		code, comment := line, ""
		if loc := lineComment.FindStringSubmatchIndex(line); loc != nil {
			code, comment = line[:loc[0]], strings.TrimSpace(line[loc[2]:loc[3]])
		}
		for _, m := range usesEntry.FindAllStringSubmatch(code, -1) {
			ref := m[1]
			switch {
			case strings.HasPrefix(ref, "./"), strings.HasPrefix(ref, "actions/"):
			case strings.HasPrefix(ref, "docker://"):
				if !pinnedImage.MatchString(ref) {
					bad = append(bad, ref)
				}
			case !pinnedRef.MatchString(ref) || !releaseComment.MatchString(comment):
				bad = append(bad, ref)
			}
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
		for _, ref := range unpinnedActions(string(body)) {
			rel, _ := filepath.Rel(repoRoot(t), path)
			t.Errorf("%s: %q is not pinned: name a third-party action by its full commit SHA with the release in a comment (`uses: owner/repo@<sha> # vX.Y.Z`), a container image by its digest (`docker://image@sha256:<digest>`)", filepath.ToSlash(rel), ref)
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
		// Flow style: every entry on the line is judged, the comment after the braces names the release.
		"      - { uses: dorny/test-reporter@v3, with: { name: go } }",
		"      steps: [{ uses: actions/checkout@v7 }, { uses: 'arduino/setup-task@v3' }]",
		"      - { uses: dorny/test-reporter@cfe4f467e06cc05e761e95598cef167f4cdde525 } # v3.3.1",
		// A container action runs an image: only a sha256 digest fixes it, never a tag.
		"      - uses: docker://alpine:3.20",
		"      - uses: docker://ghcr.io/owner/tool@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef # 1.2.0",
		"      - { uses: docker://alpine }",
	}, "\n")
	want := []string{
		"dorny/paths-filter@v4",
		"golangci/golangci-lint-action@v9",
		"docker/login-action@8aa5831fb8d48d8f76594c7ddde61ae58019f550",
		"docker/login-action@8aa5831",
		"github/codeql-action/upload-sarif@v4",
		"dorny/test-reporter@v3",
		"arduino/setup-task@v3",
		"docker://alpine:3.20",
		"docker://alpine",
	}
	if got := unpinnedActions(body); !slices.Equal(got, want) {
		t.Fatalf("unpinnedActions:\n got %q\nwant %q", got, want)
	}
}
