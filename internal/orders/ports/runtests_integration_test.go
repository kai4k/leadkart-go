//go:build integration

package ports_test

import (
	"testing"

	"go.uber.org/goleak"

	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
)

// runTests runs the binary's tests on the shared Postgres server, closed after them.
func runTests(m *testing.M) int {
	return hosttest.LeakFree(hosttest.Main(m), goleak.Find(pgtest.GoleakOptions()...))
}
