//go:build integration

// TestMain of the documents/adapters integration package: the repositories run on the permanent test server,
// the renderer and object store tests on its permanent services.

package adapters_test

import (
	"fmt"
	"os"
	"testing"

	"go.uber.org/goleak"

	"github.com/leadkart/leadkart-go/internal/common/objectstore/objectstoretest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// nolint:gochecknoglobals // canonical TestMain shared-fixture pattern
var sharedPG *pgtest.Container

func TestMain(m *testing.M) {
	code := pgtest.RunMain(m, pgtest.Config{}, func(c *pgtest.Container) {
		sharedPG = c
	})
	if err := goleak.Find(append(pgtest.GoleakOptions(), objectstoretest.GoleakOptions()...)...); err != nil {
		fmt.Fprintf(os.Stderr, "goleak: %v\n", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}
