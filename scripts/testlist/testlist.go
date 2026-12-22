// Package testlist reads a package's test names and deals them into slices:
// the shared half of scripts/testshard (prints one slice's `-run` pattern) and
// scripts/testslices (runs every slice of a slow package at once).
//
// The names come from `go test -list` on every call, so a new test needs no
// list to be updated, every test lands in exactly one slice, and the slices
// stay about the same size.
package testlist

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"sort"
	"strings"
)

// name matches the top-level names `go test -list` prints; everything else it
// prints ("ok  pkg  0.1s", build output) is not a test name.
var name = regexp.MustCompile(`^(Test|Example|Fuzz)[A-Za-z0-9_]*$`)

// Names returns the sorted, de-duplicated top-level test names of pkgs, as
// `go test -list` prints them. flags are the build-affecting flags the run
// itself will use (-tags=…, -race, -cover): naming them here is what makes the
// run reuse this compile instead of paying for a second one, because Go keys
// its build cache on the full flag set. Flags that only affect the run
// (-run, -shuffle, -timeout, -coverprofile's path) must not be passed.
func Names(ctx context.Context, flags []string, pkgs ...string) ([]string, error) {
	if len(pkgs) == 0 {
		return nil, errors.New("no package given")
	}
	args := append([]string{"test", "-list", "^(Test|Example|Fuzz)"}, flags...)
	args = append(args, pkgs...)

	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "go", args...) //nolint:gosec // G204: fixed binary, arguments are flags and package paths from the caller
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("go test -list: %w\n%s", err, stderr.String())
	}
	return ParseNames(stdout.String()), nil
}

// ParseNames returns the sorted, de-duplicated test names in `go test -list`
// output.
func ParseNames(listOutput string) []string {
	seen := map[string]struct{}{}
	var names []string
	sc := bufio.NewScanner(strings.NewReader(listOutput))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !name.MatchString(line) {
			continue
		}
		if _, dup := seen[line]; dup {
			continue
		}
		seen[line] = struct{}{}
		names = append(names, line)
	}
	sort.Strings(names)
	return names
}

// Deal returns the names of slice slice (1-based) when the sorted names are
// dealt round-robin into of slices. An empty slice is an error, so a caller
// can never report green after running nothing.
func Deal(names []string, slice, of int) ([]string, error) {
	if of < 1 {
		return nil, fmt.Errorf("-of must be at least 1, got %d", of)
	}
	if slice < 1 || slice > of {
		return nil, fmt.Errorf("-slice must be between 1 and %d, got %d", of, slice)
	}
	var out []string
	for i, n := range names {
		if i%of == slice-1 {
			out = append(out, n)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("slice %d of %d is empty (%d tests found)", slice, of, len(names))
	}
	return out, nil
}

// Pattern anchors the names so `-run` matches exactly these top-level tests and
// nothing that merely starts with one of them.
func Pattern(names []string) string {
	return "^(" + strings.Join(names, "|") + ")$"
}
