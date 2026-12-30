// typed_package_loader_test.go — type information for the gates that syntax cannot answer.
package architecture_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"golang.org/x/tools/go/packages"
)

func load(dir string, overlay map[string][]byte, patterns ...string) ([]*packages.Package, error) {
	return packages.Load(&packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedImports | packages.NeedSyntax |
			packages.NeedTypes | packages.NeedTypesInfo,
		Dir:     dir,
		Overlay: overlay,
	}, patterns...)
}

// The repo is type-checked once for every gate that asks.
var repoPackages = sync.OnceValues(func() ([]*packages.Package, error) {
	return load(filepath.Join("..", ".."), nil, "./internal/...", "./cmd/...")
})

// typedPackages type-checks the production packages under root. A fixture's
// sources are overlaid as .go files, so those in a directory only accepts takes
// must compile like the repo does. The repo is always loaded whole.
func typedPackages(t *testing.T, root, ext string, only func(dir string) bool) []*packages.Package {
	t.Helper()
	pkgs, err := repoPackages()
	if ext != ".go" {
		overlay := map[string][]byte{}
		var dirs []string
		walkErr := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ext) {
				return err
			}
			if only != nil && !only(filepath.ToSlash(filepath.Dir(p))) {
				return nil
			}
			src, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			overlay[strings.TrimSuffix(p, ext)+".go"] = src
			dirs = append(dirs, filepath.Dir(p))
			return nil
		})
		if walkErr != nil || len(dirs) == 0 {
			t.Fatalf("no fixture sources under %s: %v", root, walkErr)
		}
		pkgs, err = load(root, overlay, slices.Compact(dirs)...)
	}
	if err != nil {
		t.Fatalf("load packages under %s: %v", root, err)
	}
	for _, p := range pkgs {
		for _, e := range p.Errors {
			t.Fatalf("type-check %s: %v", p.PkgPath, e)
		}
	}
	if len(pkgs) == 0 {
		t.Fatalf("no packages under %s", root)
	}
	return pkgs
}
