package query_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

type termsReader []query.SupplierPaymentTerms

func (r termsReader) SupplierTermsByIDs(context.Context, tenant.ID, []string) ([]query.SupplierPaymentTerms, error) {
	return r, nil
}

// The days a supplier's bill is due after: its payment terms, capped at 45 for a micro or small
// supplier (MSMED Act s.15), as a posted bill's due date is.
func TestSupplierTerms_AreTheTermsABillIsDueOn(t *testing.T) {
	t.Parallel()
	h := query.NewSupplierTermsHandler(termsReader{
		{ID: "a", PaymentTermsDays: 60},
		{ID: "b", PaymentTermsDays: 60, MSMECategory: supplier.MSMESmall},
		{ID: "c", PaymentTermsDays: 30, MSMECategory: supplier.MSMEMicro},
		{ID: "d", PaymentTermsDays: 90, MSMECategory: supplier.MSMEMedium},
	})
	got, err := h.Handle(t.Context(), query.SupplierTermsQuery{TenantID: "t", SupplierIDs: []string{"a", "b", "c", "d"}})
	require.NoError(t, err)
	require.Equal(t, map[string]int{"a": 60, "b": 45, "c": 30, "d": 90}, got)

	none, err := query.NewSupplierTermsHandler(termsReader{}).Handle(t.Context(), query.SupplierTermsQuery{TenantID: "t"})
	require.NoError(t, err)
	require.Empty(t, none)
}
