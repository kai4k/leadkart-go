package query_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app/query"
)

func TestCompanyGaps_ARecordWithoutAGSTINHasGaps(t *testing.T) {
	t.Parallel()
	tn := newTenant(t, testTenantID, testTenantSlugStr)
	got, err := query.NewCompanyGapsHandler(companiesWith(t, tn)).Handle(t.Context(), query.CompanyGapsQuery{TenantID: tn.ID()})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(tn.MissingFields()) || len(got) == 0 {
		t.Fatalf("got %v, want the tenant's own %v", got, tn.MissingFields())
	}
}
