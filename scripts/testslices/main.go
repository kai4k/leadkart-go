// Command testslices runs a slow test package's slices at once, locally.
//
//	go run ./scripts/testslices -tags=integration -of=6 -p=6 -timeout=15m ./internal/orders/...
//
// Why this exists: a very large package can take tens of minutes on one core,
// which is past the 20-minute ceiling for a local run, and the repo's rule is
// to add slices rather than raise the timeout. CI already deals the package
// across `scripts/testshard` slices, one per runner; this deals the same way
// and runs the slices on the machine's own cores, against the shared test
// Postgres (whose max_connections covers the packages in flight).
//
// Output is one line per slice start and per slice finish; a failing slice's
// output is printed once, after the summary. Exit status is non-zero if any
// slice failed or timed out.
//
// Why a Go binary, not shell: Task's embedded shell has no GNU xargs (its
// `xargs -P` is Go coreutils and rejects the flag) and its `wait` does not
// carry a background job's exit status, so a shell version reports green
// after a failure.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"sync"
	"time"

	"github.com/leadkart/leadkart-go/scripts/testlist"
)

func main() { os.Exit(realMain()) }

func realMain() int {
	tags := flag.String("tags", "", "build tags passed to go test")
	of := flag.Int("of", 0, "how many slices to deal the tests into")
	parallel := flag.Int("p", 0, "how many slices to run at once (default: -of)")
	timeout := flag.Duration("timeout", 15*time.Minute, "per-slice timeout")
	cover := flag.String("cover", "", "coverprofile template, %d = slice number (empty: no coverage)")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	if err := run(ctx, *tags, *of, *parallel, *timeout, *cover, flag.Args()); err != nil {
		fmt.Fprintln(os.Stderr, "testslices:", err)
		return 1
	}
	return 0
}

func run(ctx context.Context, tags string, of, parallel int, timeout time.Duration, cover string, pkgs []string) error {
	if len(pkgs) == 0 {
		return errors.New("no package given")
	}
	if of < 1 {
		return fmt.Errorf("-of must be at least 1, got %d", of)
	}
	if parallel < 1 {
		parallel = of
	}

	// The listing compiles with the flags the slices run with, so the slices
	// reuse that compile instead of paying for a second one (Go keys its build
	// cache on the full flag set). See testlist.Names.
	names, err := testlist.Names(ctx, listFlags(tags, cover), pkgs...)
	if err != nil {
		return err
	}
	patterns, counts := make([]string, of), make([]int, of)
	for slice := range of {
		part, err := testlist.Deal(names, slice+1, of)
		if err != nil {
			return err
		}
		patterns[slice], counts[slice] = testlist.Pattern(part), len(part)
	}
	fmt.Printf("testslices: %d tests, %d slices, %d at a time, timeout %s\n", len(names), of, parallel, timeout)

	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		failing []int
		outputs = make([][]byte, of)
	)
	sem := make(chan struct{}, parallel)
	for slice := range of {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			i := slice + 1
			mu.Lock()
			fmt.Printf("slice %d/%d: starting (%d tests)\n", i, of, counts[slice])
			mu.Unlock()

			started := time.Now()
			out, err := oneSlice(ctx, tags, patterns[slice], i, timeout, cover, pkgs)
			took := time.Since(started).Round(time.Second)

			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				failing = append(failing, i)
				outputs[slice] = out
				fmt.Printf("slice %d/%d: FAIL after %s\n", i, of, took)
				return
			}
			fmt.Printf("slice %d/%d: ok in %s\n", i, of, took)
		}()
	}
	wg.Wait()

	if len(failing) > 0 {
		for _, i := range failing {
			fmt.Printf("\n===== slice %d/%d output =====\n%s", i, of, outputs[i-1])
		}
		return fmt.Errorf("%d of %d slices failed: %v", len(failing), of, failing)
	}
	return nil
}

// listFlags names the build-affecting flags oneSlice passes to `go test` for
// the given run settings, so the listing compiles the same way.
func listFlags(tags, cover string) []string {
	var flags []string
	if tags != "" {
		flags = append(flags, "-tags="+tags)
	}
	if cover != "" {
		flags = append(flags, "-cover") // oneSlice's -coverprofile; -cover is the same build
	}
	return flags
}

// oneSlice runs one slice and returns its combined output, which the caller
// prints only when the slice failed.
func oneSlice(ctx context.Context, tags, pattern string, slice int, timeout time.Duration, cover string, pkgs []string) ([]byte, error) {
	args := []string{"test", "-shuffle=on", "-timeout=" + timeout.String(), "-run", pattern}
	if tags != "" {
		args = append(args, "-tags="+tags)
	}
	if cover != "" {
		args = append(args, fmt.Sprintf("-coverprofile="+cover, slice))
	}
	args = append(args, pkgs...)

	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, "go", args...) //nolint:gosec // G204: fixed binary, arguments are flags and package paths from the Taskfile
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		return out.Bytes(), fmt.Errorf("slice %d: %w", slice, err)
	}
	return nil, nil
}
