package query_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
)

func TestGetOwnPasswordPolicy_AGoneOrZeroTenantFallsBackToTheDefault(t *testing.T) {
	t.Parallel()
	h := query.NewGetOwnPasswordPolicyHandler(tenanttest.NewFakeRepository())
	want := tenant.DefaultPasswordPolicy().MinLength()
	for _, id := range []tenancy.ID{"", testTenantID} {
		got, err := h.Handle(t.Context(), id)
		if err != nil || got.MinLength != want {
			t.Fatalf("%q: got %+v, %v", id, got, err)
		}
	}
}

func TestGetOwnPasswordPolicy_ReadsTheCompanysOwnPolicy(t *testing.T) {
	t.Parallel()
	tn := newFullyPopulatedTenant(t)
	got, err := query.NewGetOwnPasswordPolicyHandler(companiesWith(t, tn)).Handle(t.Context(), tn.ID())
	if err != nil || got.MinLength != tn.Settings().EffectivePasswordPolicy().MinLength() {
		t.Fatalf("got %+v, %v", got, err)
	}
}
