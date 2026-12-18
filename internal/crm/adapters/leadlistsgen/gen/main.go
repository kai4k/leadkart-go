// Package main (gen) writes sql/crm_lead_lists.sql, lead_list_args_gen.go and lead_walks_gen.go from leadlistsgen. Run it with
// `go generate ./internal/crm/adapters` (from the repository root), then `go tool sqlc generate`; the leadlistsgen test fails when a file differs
// from what the package renders.
package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/leadkart/leadkart-go/internal/crm/adapters/leadlistsgen"
)

func main() {
	sql, err := leadlistsgen.SQL()
	if err != nil {
		fail(err)
	}
	args, err := leadlistsgen.GoArgs()
	if err != nil {
		fail(err)
	}
	walkers, err := leadlistsgen.GoWalkers()
	if err != nil {
		fail(err)
	}
	for path, body := range map[string][]byte{
		filepath.Join("sql", "crm_lead_lists.sql"): []byte(sql),
		"lead_list_args_gen.go":                    args,
		"lead_walks_gen.go":                        walkers,
	} {
		if err := os.WriteFile(path, body, 0o600); err != nil {
			fail(err)
		}
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "leadlistsgen:", err)
	os.Exit(1)
}
