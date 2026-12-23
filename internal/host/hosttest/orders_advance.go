//go:build integration

package hosttest

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
)

// storeOrdersPolicy writes orders' policy replica of the company as the settings event would, the default changed by edit.
func StoreOrdersPolicy(t *testing.T, f HTTPFixture, tenantID string, edit func(*commercepolicy.Policy)) {
	t.Helper()
	pol := commercepolicy.Default()
	edit(&pol)
	repo := ordersadapters.NewPolicyReplicaRepository(f.Pool, pg.NewTransactor(f.Pool))
	stored, err := repo.StoreIfNewer(tenancy.WithID(t.Context(), tenancy.ID(tenantID)), tenancy.ID(tenantID), commercepolicy.Versioned{Version: 1, Policy: pol})
	if err != nil || !stored {
		t.Fatalf("store the policy: stored=%v %v", stored, err)
	}
}
