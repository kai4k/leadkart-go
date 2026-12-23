package ports_test

import (
	"os"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/inventory/ports"
)

// TestMain seals the module's list specs, as the host's registry does before it serves (ADR 0089): a list handler parses
// through its registered spec and a test that reaches one would otherwise meet an unsealed spec.
func TestMain(m *testing.M) {
	for _, s := range ports.ListSpecs() {
		if err := listquery.Seal(s); err != nil {
			panic(err)
		}
	}
	os.Exit(runTests(m))
}
