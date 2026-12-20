//go:build integration

package pg_test

import (
	"fmt"
	"os"
	"testing"

	"go.uber.org/goleak"

	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// testDB is this binary's own container, never the permanent test server: these tests alter cluster-wide
// roles and grants, which every database on a server shares. Each migration test starts from an empty
// database of its own on it.
var testDB = pgtest.NewThrowawayServer()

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
