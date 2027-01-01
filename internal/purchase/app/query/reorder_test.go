package query_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

type lowStock []query.LowStockItem

func (l lowStock) ProductsBelowReorder(_ context.Context, _ tenancy.ID, _ time.Time, onOrder map[string]int64, limit int) ([]query.LowStockItem, error) {
	return uncovered(l, onOrder, limit), nil
}

// uncovered is the readers' contract: under the level once what is on order counts, at most limit.
func uncovered(items []query.LowStockItem, onOrder map[string]int64, limit int) []query.LowStockItem {
	var out []query.LowStockItem
	for _, it := range items {
		if it.OnHand+onOrder[it.ItemID] < it.ReorderLevel && len(out) < limit {
			out = append(out, it)
		}
	}
	return out
}

type reorderReader struct {
	materials []query.LowStockItem
	open      map[string]int64
	last      map[string]query.LastPurchase
}

func (r reorderReader) MaterialsBelowReorder(_ context.Context, _ tenancy.ID, onOrder map[string]int64, limit int) ([]query.LowStockItem, error) {
	return uncovered(r.materials, onOrder, limit), nil
}

func (r reorderReader) OpenOrderQty(context.Context, tenancy.ID, string) (map[string]int64, error) {
	return r.open, nil
}

func (r reorderReader) LastPurchases(context.Context, tenancy.ID, string, []string) (map[string]query.LastPurchase, error) {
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
	res, err := h.Handle(t.Context(), query.ReorderSuggestionsQuery{TenantID: "t", Today: time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)})
	require.NoError(t, err)
	require.False(t, res.Truncated)
	got := res.Items
	require.Len(t, got, 2, "p2 is covered by its open order")
	require.Equal(t, query.ReorderKindProduct, got[0].Kind)
	require.EqualValues(t, 50, got[0].SuggestedQty, "100 - 20 on hand - 30 on order")
	require.Equal(t, "Sun Remedies", got[0].Last.SupplierName)
	require.Equal(t, query.ReorderKindMaterial, got[1].Kind)
	require.EqualValues(t, 400, got[1].SuggestedQty)
	require.Nil(t, got[1].Last)
}

// A full window of items already on order must not hide the item that does need ordering (PBI-101).
func TestReorderSuggestions_CoveredItemsTakeNoSlot(t *testing.T) {
	t.Parallel()
	var items lowStock
	open := map[string]int64{}
	for i := range query.ReorderLimit {
		id := fmt.Sprintf("covered%d", i)
		items = append(items, query.LowStockItem{ItemID: id, ReorderLevel: 10})
		open[id] = 10
	}
	items = append(items, query.LowStockItem{ItemID: "needed", OnHand: 1, ReorderLevel: 10})
	h := query.NewReorderSuggestionsHandler(items, reorderReader{open: open})
	got, err := h.Handle(t.Context(), query.ReorderSuggestionsQuery{TenantID: "t", Today: time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)})
	require.NoError(t, err)
	require.Len(t, got.Items, 1)
	require.Equal(t, "needed", got.Items[0].ItemID)
	require.False(t, got.Truncated)
}
