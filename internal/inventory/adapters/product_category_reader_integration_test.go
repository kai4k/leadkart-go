//go:build integration

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
)

// SQL-contract: ListProductCategoryGstDefaults reads the platform reference table
// shared.product_category_gst_defaults (no RLS, no tenant, written only by migrations) in category
// order. The reader moved here from common/refdata (conformance L0 fix round 1): Inventory is its one
// consumer. The rows asserted are the BRD Appendix C.5 seed of migration 20260605000002.
func TestProductCategoryReader_ListsTheReferenceTableInCategoryOrder(t *testing.T) {
	t.Parallel()
	pool := sharedPG.Pool(t) // first: building this test's database is not part of the read's deadline
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	got, err := inventoryadapters.NewProductCategoryReader(pool).ListProductCategories(ctx)
	require.NoError(t, err)

	seen := make(map[string]bool, len(got))
	for i, c := range got {
		if i > 0 {
			require.Less(t, got[i-1].Category, c.Category, "category order, one row per category")
		}
		seen[c.Category] = true
	}
	for _, want := range []string{"General", "Gynaecology", "Paediatrics", "Diabetic", "Cardiac", "Ortho", "Nephrology", "Ayurvedic", "Nutraceuticals"} {
		require.True(t, seen[want], "seeded category %q", want)
	}
}
