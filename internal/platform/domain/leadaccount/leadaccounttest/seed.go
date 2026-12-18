package leadaccounttest

import (
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
)

// SeedComplimentary stores a company's account on a complimentary entitlement with the given allowance (nil:
// unlimited) and no end date or daily cap, as staff would have set it.
func SeedComplimentary(t testing.TB, r *FakeRepository, tenant leadaccount.TenantID, allowance *int, now time.Time) {
	t.Helper()
	a, err := leadaccount.NewForTenant(tenant, "Seed Pharma", "seed-"+string(tenant)[:8], now)
	if err != nil {
		t.Fatalf("seed account: %v", err)
	}
	e, err := leadaccount.NewEntitlement(leadaccount.ModeComplimentary, allowance, nil, nil, leadaccount.BusinessDay(now))
	if err != nil {
		t.Fatalf("seed entitlement: %v", err)
	}
	if err := a.ChangeEntitlement(e, "0192f7a0-0000-7000-8000-000000000001", "seed", now); err != nil {
		t.Fatalf("seed set entitlement: %v", err)
	}
	if err := r.Add(t.Context(), a); err != nil {
		t.Fatalf("seed add: %v", err)
	}
}
