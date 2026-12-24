// Package main prints the packages whose unit tests a change can affect: the
// packages holding the changed files and every package that imports them,
// test imports included. A pull request runs those (`task ci:test` with BASE);
// the push to main runs ./... .
//
//	go run ./scripts/testaffected -base=HEAD^1
//
// It prints ./... whenever the import graph cannot answer: a changed file that
// is not Go or Markdown (go.mod, Taskfile.yml, migrations, SQL, openapi.yaml,
// testdata), or a Go file outside every package (a deleted package).
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// alwaysRun are the packages whose unit tests read other packages' source or
// repository documents as text, which the import graph does not show.
// TestAlwaysRunCoversSourceReaders fails when one is missing.
var alwaysRun = []string{
	"cmd/import-workbook",
	"cmd/import-workbook/workbook",
	"cmd/worker",
	"internal/common/config",
	"internal/common/openapi",
	"internal/common/pg",
	"internal/crm/adapters/leadlistsgen",
	"internal/host",
	"internal/identity/ports",
	"internal/orders/ports",
	"internal/platform/ports",
}

// pkg is one `go list` package, its Dir made relative to the module root.
type pkg struct {
	Dir, ImportPath                    string
	Imports, TestImports, XTestImports []string
}

func main() {
	base := flag.String("base", "", "git revision to compare HEAD with")
	flag.Parse()
	out, err := run(context.Background(), *base)
	if err != nil {
		fmt.Fprintln(os.Stderr, "testaffected:", err)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "testaffected: %d selected: %s\n", len(out), strings.Join(out, " "))
	fmt.Println(strings.Join(out, "\n"))
}

func run(ctx context.Context, base string) ([]string, error) {
	if base == "" {
		return nil, errors.New("-base is required")
	}
	// --no-renames lists a moved file at both its old and its new path.
	diff, err := exec.CommandContext(ctx, "git", "diff", "--name-only", "--no-renames", base, "HEAD").Output() //nolint:gosec // base comes from CI
	if err != nil {
		return nil, fmt.Errorf("git diff %s: %w", base, err)
	}
	pkgs, err := list(ctx)
	if err != nil {
		return nil, err
	}
	return affected(pkgs, strings.Fields(string(diff))), nil
}

func list(ctx context.Context) ([]pkg, error) {
	raw, err := exec.CommandContext(ctx, "go", "list", "-json=Dir,ImportPath,Imports,TestImports,XTestImports", "./...").Output()
	if err != nil {
		return nil, fmt.Errorf("go list: %w", err)
	}
	wd, err := os.Getwd()
	if err != nil {
		return nil, fmt.Errorf("getwd: %w", err)
	}
	var out []pkg
	for dec := json.NewDecoder(bytes.NewReader(raw)); ; {
		var p pkg
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			return out, nil
		} else if err != nil {
			return nil, fmt.Errorf("go list output: %w", err)
		}
		rel, err := filepath.Rel(wd, p.Dir)
		if err != nil {
			return nil, fmt.Errorf("package dir: %w", err)
		}
		p.Dir = filepath.ToSlash(rel)
		out = append(out, p)
	}
}

// affected answers ./-relative package patterns, or ./... when in doubt.
func affected(pkgs []pkg, changed []string) []string {
	all := []string{"./..."}
	byDir := map[string]string{}
	for _, p := range pkgs {
		byDir[p.Dir] = p.ImportPath
	}
	hit := map[string]bool{}
	for _, f := range changed {
		switch path.Ext(f) {
		case ".md":
		case ".go":
			ip, ok := byDir[path.Dir(f)]
			if !ok {
				return all
			}
			hit[ip] = true
		default:
			return all
		}
	}
	isHit := func(ip string) bool { return hit[ip] }
	for grew := true; grew; {
		grew = false
		for _, p := range pkgs {
			if !hit[p.ImportPath] && slices.ContainsFunc(p.Imports, isHit) {
				hit[p.ImportPath], grew = true, true
			}
		}
	}
	// Test imports do not travel further: nothing sees another package's tests.
	var out []string
	for _, p := range pkgs {
		if hit[p.ImportPath] || slices.ContainsFunc(p.TestImports, isHit) || slices.ContainsFunc(p.XTestImports, isHit) || slices.Contains(alwaysRun, p.Dir) {
			out = append(out, "./"+p.Dir)
		}
	}
	return out
}
