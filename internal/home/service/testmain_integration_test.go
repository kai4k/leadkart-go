//go:build integration

package service_test

import (
	"os"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"go.uber.org/goleak"
)

func TestMain(m *testing.M) {
	os.Exit(hosttest.LeakFree(hosttest.Main(m), goleak.Find(pgtest.GoleakOptions()...)))
}
