package identitytest_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa/mfatest"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
)

// The fake honours the contract the Postgres repository does (review sec1 M10, round 2 item 4).
func TestMfaFakeRepository_HonoursTheRepositoryContract(t *testing.T) {
	t.Parallel()
	t.Run("repository contract", func(t *testing.T) { // arch-test:serial — one repository contract; its cases share one repository
		identitytest.MfaRepositoryContract(t, mfatest.NewFakeBox("k1"), func() mfa.Repository { return mfatest.NewFakeRepository() },
			func(*testing.T) string { return uuid.NewString() })
	})
}

// The fake counts codes as the domain and the Postgres statement do (round 4).
func TestMfaFakeCodeCounts_HonourTheContract(t *testing.T) {
	t.Parallel()
	t.Run("code counts contract", func(t *testing.T) { // arch-test:serial — one contract; its cases share one store
		identitytest.MfaCodeCountsContract(t, mfatest.NewFakeCodeCounts(), func(*testing.T) string { return uuid.NewString() })
	})
}
