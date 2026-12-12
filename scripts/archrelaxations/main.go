// Command archrelaxations regenerates the relaxation table of internal/architecture/KNOWN_VIOLATIONS.md
// from the allowlists in internal/architecture/*_test.go (see package relaxations).
//
// Run it from the repository root. It prints the whole document with the new table; with -w it
// rewrites the file in place.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/leadkart/leadkart-go/scripts/archrelaxations/relaxations"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "archrelaxations:", err)
		os.Exit(1)
	}
}

func run(args []string, out *os.File) error {
	fs := flag.NewFlagSet("archrelaxations", flag.ContinueOnError)
	dir := fs.String("dir", filepath.Join("internal", "architecture"), "the architecture suite directory")
	write := fs.Bool("w", false, "rewrite KNOWN_VIOLATIONS.md in place instead of printing it")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("parse flags: %w", err)
	}
	rows, err := relaxations.Collect(*dir)
	if err != nil {
		return fmt.Errorf("collect: %w", err)
	}
	path := filepath.Join(*dir, "KNOWN_VIOLATIONS.md")
	doc, err := os.ReadFile(path) //nolint:gosec // the suite's own document
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	next, err := relaxations.Splice(string(doc), relaxations.Render(rows))
	if err != nil {
		return fmt.Errorf("splice %s: %w", path, err)
	}
	if *write {
		if err := os.WriteFile(path, []byte(next), 0o600); err != nil { //nolint:gosec // the suite's own document
			return fmt.Errorf("write %s: %w", path, err)
		}
		return nil
	}
	if _, err := fmt.Fprint(out, next); err != nil {
		return fmt.Errorf("print: %w", err)
	}
	return nil
}
