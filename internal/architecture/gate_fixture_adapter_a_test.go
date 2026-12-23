// gate_fixture_adapter_a_test.go — helpers that let a gate written as a plain walk over
// internal/ run against a negative fixture (testdata/negative/<gate>/, sources named *.go.txt).

package architecture_test

import (
	"gopkg.in/yaml.v3"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fxaWalk is walkGoFiles for a gate driven by runGate: it reads the sources under dir whose
// names end in ext (".go" on the repo, ".go.txt" in a fixture) and hands fn each path with
// ext replaced by ".go", so the gate's path logic reads the same on both trees.
func fxaWalk(t *testing.T, ext, dir string, includeTests bool, fn func(path string, src []byte)) {
	t.Helper()
	if _, err := os.Stat(dir); err != nil {
		return
	}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ext) {
			return nil
		}
		goPath := strings.TrimSuffix(path, ext) + ".go"
		if !includeTests && strings.HasSuffix(filepath.ToSlash(dir), "/internal") && compositionRootSource("internal/"+strings.TrimPrefix(filepath.ToSlash(goPath), filepath.ToSlash(dir)+"/")) {
			return nil
		}
		if !includeTests && strings.HasSuffix(goPath, "_test.go") {
			return nil
		}
		src, rerr := os.ReadFile(path)
		if rerr != nil {
			t.Errorf("read %s: %v", path, rerr)
			return nil
		}
		if isGeneratedSource(src) {
			return nil
		}
		if !includeTests && strings.Contains(string(src[:min(len(src), 4096)]), "//go:build integration") {
			return nil
		}
		fn(goPath, src)
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", dir, err)
	}
}

// fxaKey is path as a slash path relative to root: a finding key that reads the same on the
// repo and in a fixture.
func fxaKey(root, path string) string {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return filepath.ToSlash(path)
	}
	return filepath.ToSlash(rel)
}

// fxaModules is modulesUnderInternal over root/internal.
func fxaModules(root string) []string {
	entries, err := os.ReadDir(filepath.Join(root, "internal"))
	if err != nil {
		return nil
	}
	var mods []string
	for _, e := range entries {
		if e.IsDir() && e.Name() != "common" && e.Name() != "architecture" && e.Name() != "host" {
			mods = append(mods, e.Name())
		}
	}
	return mods
}

// fxaRoutes is scanAllRoutes for a gate driven by runGate: the repo scan on the repo, a scan of
// the fixture's sources (ext ".go.txt") otherwise.
func fxaRoutes(t *testing.T, root, ext string) ([]routeReg, []routeOffence) {
	t.Helper()
	if ext == ".go" {
		return scanAllRoutes(t)
	}
	files := map[string][]byte{}
	for _, f := range mustSourceTree(t, root, ext) {
		files[f.rel] = f.src
	}
	return scanRepoFiles(files, false)
}

func mustSourceTree(t *testing.T, root, ext string) []sourceFile {
	t.Helper()
	files, err := sourceTree(root, "internal", ext)
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return files
}

// fxaSpec is loadSpec for a gate driven by runGate: the repo's spec on the repo, the fixture's
// api/openapi.yaml otherwise.
func fxaSpec(t *testing.T, root, ext string) map[string]any {
	t.Helper()
	if ext == ".go" {
		return loadSpec(t)
	}
	raw, err := readFileBytes(filepath.Join(root, "api", "openapi.yaml"))
	if err != nil {
		t.Fatalf("read fixture openapi.yaml: %v", err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal fixture openapi.yaml: %v", err)
	}
	return doc
}
