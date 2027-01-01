package query_test

import (
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
)

func TestGetOwnPasswordPolicy_AMissingTenantIsAnError(t *testing.T) {
	t.Parallel()
	h := query.NewGetOwnPasswordPolicyHandler(tenanttest.NewFakeRepository())
	for _, id := range []tenancy.ID{"", testTenantID} {
		if _, err := h.Handle(t.Context(), id); !errors.Is(err, tenant.ErrNotFound) {
			t.Errorf("%q: err = %v, want tenant not found", id, err)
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
