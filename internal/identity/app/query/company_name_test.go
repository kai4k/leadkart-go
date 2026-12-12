package query_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app/query"
)

func TestCompanyName_IsTheDisplayName(t *testing.T) {
	t.Parallel()
	tn := newFullyPopulatedTenant(t)
	got, err := query.NewCompanyNameHandler(companiesWith(t, tn)).Handle(t.Context(), query.CompanyNameQuery{TenantID: tn.ID()})
	if err != nil || got != "Acme Pharma" {
		t.Fatalf("got %q, %v", got, err)
	}
}
