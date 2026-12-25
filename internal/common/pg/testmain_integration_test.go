//go:build integration

package pg_test

import (
	"fmt"
	"os"
	"testing"

	"go.uber.org/goleak"

	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// testDB is the permanent test server. Each migration test starts from an empty database of its own on it.
// Roles are server-wide and shared with every other run: a test never commits a change to leadkart_app, and
// names a role of its own after its database, which takes the role with it.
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
