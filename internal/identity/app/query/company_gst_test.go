package query_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
)

func companiesWith(t *testing.T, tn *tenant.Tenant) query.CompanyReader {
	t.Helper()
	repo := tenanttest.NewFakeRepository()
	if err := repo.Add(t.Context(), tn); err != nil {
		t.Fatal(err)
	}
	return repo
}

func TestCompanyGST_StateCodeIsTheGSTINsFirstTwoDigits(t *testing.T) {
	t.Parallel()
	tn := newFullyPopulatedTenant(t)
	got, err := query.NewCompanyGSTHandler(companiesWith(t, tn)).Handle(t.Context(), query.CompanyGSTQuery{TenantID: tn.ID()})
	if err != nil {
		t.Fatal(err)
	}
	if got.StateCode != "29" || got.Name != "Acme Pharma" || !got.HasAddressState {
		t.Fatalf("got %+v", got)
	}
}

func TestCompanyGST_NoGSTINAnswersBlankState(t *testing.T) {
	t.Parallel()
	tn := newTenant(t, testTenantID, testTenantSlugStr)
	got, err := query.NewCompanyGSTHandler(companiesWith(t, tn)).Handle(t.Context(), query.CompanyGSTQuery{TenantID: tn.ID()})
	if err != nil {
		t.Fatal(err)
	}
	if got.StateCode != "" {
		t.Fatalf("StateCode = %q, want blank: a state is never filled from another field", got.StateCode)
	}
}

func TestCompanyGST_RejectsZeroTenant(t *testing.T) {
	t.Parallel()
	if _, err := query.NewCompanyGSTHandler(tenanttest.NewFakeRepository()).Handle(t.Context(), query.CompanyGSTQuery{}); err == nil {
		t.Fatal("want an error")
	}
}
