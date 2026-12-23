package main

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

func TestAffected(t *testing.T) {
	t.Parallel()
	pkgs := []pkg{
		{Dir: "a", ImportPath: "m/a"},
		{Dir: "b", ImportPath: "m/b", Imports: []string{"m/a"}},
		{Dir: "c", ImportPath: "m/c", Imports: []string{"m/b"}},
		{Dir: "d", ImportPath: "m/d", XTestImports: []string{"m/b"}},
		{Dir: "e", ImportPath: "m/e", Imports: []string{"m/d"}},
		{Dir: "cmd/worker", ImportPath: "m/cmd/worker"},
	}
	all := []string{"./..."}
	for name, tc := range map[string]struct{ changed, want []string }{
		"dependents and test importers": {[]string{"a/x.go", "README.md"}, []string{"./a", "./b", "./c", "./d", "./cmd/worker"}},
		"docs only":                     {[]string{"docs/x.md"}, []string{"./cmd/worker"}},
		"go.mod":                        {[]string{"a/x.go", "go.mod"}, all},
		"migration":                     {[]string{"migrations/1.sql"}, all},
		"workflow":                      {[]string{".github/workflows/ci.yml"}, all},
		"deleted package":               {[]string{"gone/x.go"}, all},
	} {
		if got := affected(pkgs, tc.changed); !slices.Equal(got, tc.want) {
			t.Errorf("%s: affected(%q) = %q, want %q", name, tc.changed, got, tc.want)
		}
	}
}

// relLiteral is a quoted path that leaves the test's own directory.
var relLiteral = regexp.MustCompile(`"(\.\.(?:/[\w.-]+)*)"`)

// A unit test that names another directory's Go source or a Markdown file reads
// it as text, so a change there must run it: its package belongs in alwaysRun.
func TestAlwaysRunCoversSourceReaders(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(file string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(file, "_test.go") {
			return err
		}
		rel, err := filepath.Rel(root, file)
		if err != nil {
			return err
		}
		dir := path.Dir(filepath.ToSlash(rel))
		// The architecture gates run in full on every change; scripts/ holds this test.
		if dir == "internal/architecture" || dir == "scripts/testaffected" || slices.Contains(alwaysRun, dir) {
			return nil
		}
		src, err := os.ReadFile(file) //nolint:gosec // repository sources
		if err != nil {
			return err
		}
		if strings.Contains(string(src), "//go:build "+"integration") || !strings.Contains(string(src), "func Test") {
			return nil
		}
		for _, m := range relLiteral.FindAllStringSubmatch(string(src), -1) {
			target := filepath.Join(filepath.Dir(file), filepath.FromSlash(m[1]))
			info, err := os.Stat(target)
			if err != nil || (!info.IsDir() && !strings.HasSuffix(target, ".go") && !strings.HasSuffix(target, ".md")) {
				continue
			}
			t.Errorf("%s reads %s: add %q to alwaysRun", filepath.ToSlash(rel), m[1], dir)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
