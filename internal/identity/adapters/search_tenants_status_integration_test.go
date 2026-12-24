//go:build integration

// arch-test:no-timeout-needed — a handful of single-statement queries on t.Context().

package adapters_test

import (
	"slices"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
)

// Operators search suspended companies too, and the database holds no status but
// pending, active and suspended (ADR 0071: a company is never deleted).
func TestSearchIndex_FindsSuspendedTenantsAndTheStatusSetIsClosed(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	tn := seedTenant(t, adapters.NewTenantRepository(pool, tx))
	id := tenancy.ID(tn.ID().String())
	if err := identitytest.ForceTenantStatus(t.Context(), t, pool, id, "suspended", false); err != nil {
		t.Fatalf("suspend: %v", err)
	}

	hits, err := adapters.NewSearchIndexPG(pool, tx).SearchTenants(t.Context(), tn.Slug().String(), 20)
	if err != nil {
		t.Fatalf("SearchTenants: %v", err)
	}
	if !slices.ContainsFunc(hits, func(h query.SearchTenantHit) bool { return h.ID == id.String() && h.Status == "suspended" }) {
		t.Errorf("the suspended tenant is not found: %+v", hits)
	}

	for _, status := range []string{"pending_deletion", "deleted"} {
		if err := identitytest.ForceTenantStatus(t.Context(), t, pool, id, status, false); err == nil {
			t.Errorf("the database accepted the status %s", status)
		}
	}
}
