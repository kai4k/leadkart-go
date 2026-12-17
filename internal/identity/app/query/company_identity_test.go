package query_test

import (
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
)

func TestCompanyIdentity_IsTheNameAndSlug(t *testing.T) {
	t.Parallel()
	tn := newFullyPopulatedTenant(t)
	got, err := query.NewCompanyIdentityHandler(companiesWith(t, tn)).Handle(t.Context(), query.CompanyIdentityQuery{TenantID: tn.ID()})
	if err != nil || got.DisplayName != "Acme Pharma" || got.Slug != tn.Slug().String() || got.ID != tn.ID() {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestCompanyIdentity_UnknownCompanyIsNotFound(t *testing.T) {
	t.Parallel()
	tn := newFullyPopulatedTenant(t)
	_, err := query.NewCompanyIdentityHandler(tenanttest.NewFakeRepository()).Handle(t.Context(), query.CompanyIdentityQuery{TenantID: tn.ID()})
	if !errors.Is(err, tenant.ErrNotFound) {
		t.Fatalf("err = %v, want tenant.ErrNotFound", err)
	}
}
