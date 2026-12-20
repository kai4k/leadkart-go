//go:build integration

package main

import (
	"os"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// apiDB is the one Postgres server of this test binary; every test takes its own database from it.
var apiDB = pgtest.NewServer()

func TestMain(m *testing.M) {
	os.Exit(apiDB.RunMain(m))
}
