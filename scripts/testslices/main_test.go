package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// sliceDir writes a throwaway single-package module whose tests are named so
// the deal is predictable, and makes it the working directory.
func sliceDir(t *testing.T, testFiles map[string]string) {
	t.Helper()
	dir := t.TempDir()
	write(t, filepath.Join(dir, "go.mod"), "module slicestest\n\ngo 1.26\n")
	for name, body := range testFiles {
		write(t, filepath.Join(dir, name), body)
	}
	t.Chdir(dir)
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The whole point of the tool: a slice that fails must fail the run. A shell
// version reports green here (Task's `wait` does not carry the status).
// arch-test:serial — t.Chdir changes the process working directory, so these
// cannot run in parallel.
func TestRun_ReportsAFailingSlice(t *testing.T) {
	sliceDir(t, map[string]string{
		"pass_test.go": `package slicestest

import "testing"

func TestAAA_Passes(t *testing.T) {}
`,
		"fail_test.go": `package slicestest

import "testing"

func TestZZZ_Fails(t *testing.T) { t.Fatal("boom") }
`,
	})

	err := run(t.Context(), "", 2, 2, time.Minute, "", []string{"./..."})
	if err == nil {
		t.Fatal("run reported success, want the failing slice to fail the run")
	}
	if !strings.Contains(err.Error(), "1 of 2 slices failed") || !strings.Contains(err.Error(), "[2]") {
		t.Fatalf("run error = %q, want it to name slice 2 as the failing one", err)
	}
}

// Both slices passing is a clean run, and every test ran.
// arch-test:serial — t.Chdir changes the process working directory, so these
// cannot run in parallel.
func TestRun_AllSlicesPass(t *testing.T) {
	sliceDir(t, map[string]string{
		"pass_test.go": `package slicestest

import "testing"

func TestAAA_One(t *testing.T) {}
func TestBBB_Two(t *testing.T) {}
`,
	})

	if err := run(t.Context(), "", 2, 2, time.Minute, "", []string{"./..."}); err != nil {
		t.Fatalf("run = %v, want nil", err)
	}
}

// A package with nothing to run must fail rather than report green.
// arch-test:serial — t.Chdir changes the process working directory, so these
// cannot run in parallel.
func TestRun_RefusesAPackageWithNoTests(t *testing.T) {
	sliceDir(t, map[string]string{
		"empty_test.go": `package slicestest
`,
	})

	if err := run(t.Context(), "", 1, 1, time.Minute, "", []string{"./..."}); err == nil {
		t.Fatal("run accepted a package with no tests")
	}
}
