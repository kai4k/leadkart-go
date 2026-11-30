package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

type lowStock []query.LowStockItem

func (l lowStock) ProductsBelowReorder(context.Context, tenant.ID, time.Time, int) ([]query.LowStockItem, error) {
	return l, nil
}

type reorderReader struct {
	materials []query.LowStockItem
	open      map[string]int64
	last      map[string]query.LastPurchase
}

func (r reorderReader) MaterialsBelowReorder(context.Context, tenant.ID, int) ([]query.LowStockItem, error) {
	return r.materials, nil
}

func (r reorderReader) OpenOrderQty(context.Context, tenant.ID, string, []string) (map[string]int64, error) {
	return r.open, nil
}

func (r reorderReader) LastPurchases(context.Context, tenant.ID, string, []string) (map[string]query.LastPurchase, error) {
	return r.last, nil
}

// PUR-I21: an item under its reorder level is suggested for the quantity that takes it back to the level,
// less what is already on order; an item fully covered by open orders is not suggested.
func TestReorderSuggestions(t *testing.T) {
	t.Parallel()
	h := query.NewReorderSuggestionsHandler(
		lowStock{{ItemID: "p1", Name: "Paracetamol", OnHand: 20, ReorderLevel: 100}, {ItemID: "p2", Name: "Cough syrup", OnHand: 0, ReorderLevel: 50}},
		reorderReader{
			materials: []query.LowStockItem{{ItemID: "m1", Name: "Carton", OnHand: 100, ReorderLevel: 500}},
			open:      map[string]int64{"p1": 30, "p2": 60},
			last:      map[string]query.LastPurchase{"p1": {SupplierID: "s1", SupplierName: "Sun Remedies", RatePaise: 4000}},
		})
	got, err := h.Handle(t.Context(), query.ReorderSuggestionsQuery{TenantID: "t", Today: time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)})
	require.NoError(t, err)
	require.Len(t, got, 2, "p2 is covered by its open order")
	require.Equal(t, query.ReorderKindProduct, got[0].Kind)
	require.EqualValues(t, 50, got[0].SuggestedQty, "100 - 20 on hand - 30 on order")
	require.Equal(t, "Sun Remedies", got[0].Last.SupplierName)
	require.Equal(t, query.ReorderKindMaterial, got[1].Kind)
	require.EqualValues(t, 400, got[1].SuggestedQty)
	require.Nil(t, got[1].Last)
}
