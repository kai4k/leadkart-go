// Package main prints the `go test -run` pattern for one slice of a
// package's tests, so a slow test package can run on several CI runners
// at once without anyone keeping a list of test names.
//
//	go run ./scripts/testshard -tags=integration -slice=1 -of=4 ./internal/orders/...
//	→ ^(TestA|TestE|TestI)$
//
// Why a generated pattern, not hand-written prefixes: a prefix list
// (`^TestHTTP_[A-F]`) silently skips any test whose name fits no prefix.
// Here the names come from `go test -list` on every run, are sorted, and
// are dealt round-robin: every test is in exactly one slice, a new test
// needs no CI change, and the slices stay about the same size.
// The listing and dealing live in scripts/testlist, shared with
// scripts/testslices, which runs every slice at once locally.
//
// Why a Go binary, not shell: Task's embedded shell has no awk / paste on
// Windows (same reason as scripts/devenv).
//
// Invoked by `task ci:test:int:shard` when SLICES is set. Output is the
// pattern on stdout; it exits non-zero when the slice would be empty, so a
// runner can never report green after running nothing.
//
// -flags names the build-affecting flags the slice will run with (-race,
// -cover), because a listing compiled with different flags than the run is
// thrown away by Go's build cache and the shard pays for the package twice:
// once to list its tests, once to run them.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/leadkart/leadkart-go/scripts/testlist"
)

func main() {
	tags := flag.String("tags", "", "build tags passed to go test -list")
	buildFlags := flag.String("flags", "", "space-separated build-affecting flags the run will use (e.g. \"-race -cover\"); the listing compiles with them so the run reuses that compile")
	slice := flag.Int("slice", 0, "which slice to print, 1-based")
	of := flag.Int("of", 0, "how many slices the tests are dealt into")
	flag.Parse()

	pattern, err := run(context.Background(), *tags, strings.Fields(*buildFlags), *slice, *of, flag.Args())
	if err != nil {
		fmt.Fprintln(os.Stderr, "testshard:", err)
		os.Exit(1)
	}
	fmt.Println(pattern)
}

func run(ctx context.Context, tags string, buildFlags []string, slice, of int, pkgs []string) (string, error) {
	flags := buildFlags
	if tags != "" {
		flags = append([]string{"-tags=" + tags}, flags...)
	}
	names, err := testlist.Names(ctx, flags, pkgs...)
	if err != nil {
		return "", err
	}
	part, err := testlist.Deal(names, slice, of)
	if err != nil {
		return "", err
	}
	return testlist.Pattern(part), nil
}
