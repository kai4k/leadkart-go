//go:build integration

// Package hosttest is the shared harness of the HTTP tests: it builds the real handler in-process over a
// per-test database (internal/common/pgtest) so a module's ports tests and test/e2e drive the wired API.
package hosttest

import (
	"fmt"
	"os"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// Main runs a test binary's tests against the shared Postgres server and closes it after; call it from TestMain.
func Main(m *testing.M) int { return pgtest.Shared().RunMain(m) }

// LeakFree folds a goroutine-leak finding (goleak.Find, ADR 0019) into a TestMain exit code.
func LeakFree(code int, leaks error) int {
	if leaks != nil {
		fmt.Fprintf(os.Stderr, "goleak: %v\n", leaks)
		if code == 0 {
			return 1
		}
	}
	return code
}
