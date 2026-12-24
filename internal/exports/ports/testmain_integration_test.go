//go:build integration

package ports_test

import (
	"os"
	"testing"

	"go.uber.org/goleak"

	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
)

func TestMain(m *testing.M) {
	os.Exit(hosttest.LeakFree(hosttest.Main(m), goleak.Find(pgtest.GoleakOptions()...)))
}
