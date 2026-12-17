package identitytest_test

import (
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/impersonation"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
)

// The fake honours the contract the Postgres store does.
func TestImpersonationMemoryStore_HonoursTheStoreContract(t *testing.T) {
	t.Parallel()
	t.Run("store contract", func(t *testing.T) { // arch-test:serial — one store contract; its cases move one shared clock
		identitytest.ImpersonationStoreContract(t, time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC),
			func(now func() time.Time) impersonation.Store { return identitytest.NewImpersonationMemoryStore(now) })
	})
}
