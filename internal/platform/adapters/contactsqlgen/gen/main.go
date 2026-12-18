// Package main (gen) rewrites the generated region of sql/unverified_contacts.sql from contactsqlgen. Run it with `go generate ./internal/platform/adapters`
// (from the repository root), then `go tool sqlc generate`; the contactsqlgen test fails when the region differs from what the package renders.
package main

import (
	"fmt"
	"os"

	"github.com/leadkart/leadkart-go/internal/platform/adapters/contactsqlgen"
)

const file = "sql/unverified_contacts.sql"

func main() {
	raw, err := os.ReadFile(file)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	out, err := contactsqlgen.Replace(string(raw))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := os.WriteFile(file, []byte(out), 0o600); err != nil { //nolint:gosec // G703: file is a constant path of this repository
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
