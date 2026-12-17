package ports

import (
	"os"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
)

// TestMain seals the module's list specs, as cmd/api's registry does before it serves (ADR 0089): a list handler parses
// through its registered spec and a test that reaches one would otherwise meet an unsealed spec.
func TestMain(m *testing.M) {
	for _, s := range ListSpecs() {
		if err := listquery.Seal(s); err != nil {
			panic(err)
		}
	}
	os.Exit(m.Run())
}
