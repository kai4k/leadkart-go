//go:build integration

package main

import (
	"fmt"
	"os"
	"testing"

	"go.uber.org/goleak"

	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// testDB is the one Postgres server of this test binary; every test takes its own database from it.
var testDB = pgtest.NewServer()

func TestMain(m *testing.M) {
	code := testDB.RunMain(m)
	if err := goleak.Find(pgtest.GoleakOptions()...); err != nil {
		fmt.Fprintf(os.Stderr, "goleak: %v\n", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}
