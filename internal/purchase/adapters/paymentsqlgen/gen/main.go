// Package main (gen) rewrites the generated region of sql/payments.sql from paymentsqlgen. Run it with `go generate ./internal/purchase/adapters`
// (from the repository root), then `go tool sqlc generate`; the paymentsqlgen test fails when the region differs from what the package renders.
package main

import (
	"fmt"
	"os"

	"github.com/leadkart/leadkart-go/internal/purchase/adapters/paymentsqlgen"
)

const file = "sql/payments.sql"

func main() {
	raw, err := os.ReadFile(file)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	out, err := paymentsqlgen.Replace(string(raw))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := os.WriteFile(file, []byte(out), 0o600); err != nil { //nolint:gosec // G703: file is a constant path of this repository
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
