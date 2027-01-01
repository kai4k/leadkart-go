package query

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// The two kinds of item a reorder suggestion names (the kinds of a purchase-order line).
const (
	ReorderKindProduct  = "product"
	ReorderKindMaterial = "material"
)

// LowStockItem is an item at or under its reorder level.
type LowStockItem struct {
	ItemID       string
	Name         string
	OnHand       int64
	ReorderLevel int64
}

// LastPurchase is the latest receipt of an item: who supplied it and at what rate.
type LastPurchase struct {
	SupplierID   string
	SupplierName string
	RatePaise    int64
	ReceivedOn   time.Time
}

// LowStockReader answers the products under their reorder level once onOrder (units on open orders, by
// product) is counted as stock, sellable stock only (the Inventory rule of its own low-stock alert), the
// lowest first, at most limit. Bound at the composition root to Inventory's reader.
type LowStockReader interface {
	ProductsBelowReorder(ctx context.Context, tenantID tenancy.ID, today time.Time, onOrder map[string]int64, limit int) ([]LowStockItem, error)
}

// ReorderReader is Purchase's side of the suggestions: packing material under its reorder level once what
// is on order is counted, what is on order and not yet received, and the last purchase of each item.
type ReorderReader interface {
	MaterialsBelowReorder(ctx context.Context, tenantID tenancy.ID, onOrder map[string]int64, limit int) ([]LowStockItem, error)
	OpenOrderQty(ctx context.Context, tenantID tenancy.ID, kind string) (map[string]int64, error)
	LastPurchases(ctx context.Context, tenantID tenancy.ID, kind string, itemIDs []string) (map[string]LastPurchase, error)
}

// ReorderSuggestion is one item to order: it is under its reorder level once what is already on order is
// counted, with the quantity that takes it back to the level and the last supplier and rate.
type ReorderSuggestion struct {
	Kind         string
	ItemID       string
	Name         string
	OnHand       int64
	ReorderLevel int64
	OnOrder      int64
	SuggestedQty int64
	Last         *LastPurchase
}

// ReorderSuggestionsQuery is the input of GET /purchase/reorder-suggestions.
type ReorderSuggestionsQuery struct {
	TenantID tenancy.ID
	Today    time.Time
}

// ReorderLimit bounds each kind of the suggestions (the lowest stock first).
const ReorderLimit = 100

// ReorderSuggestions is what to order; Truncated says a kind had more than [ReorderLimit] items.
type ReorderSuggestions struct {
	Items     []ReorderSuggestion
	Truncated bool
}

// ReorderSuggestionsHandler lists what to order (MARG's "order to party" from reorder levels).
type ReorderSuggestionsHandler struct {
	stock LowStockReader
	r     ReorderReader
}

// NewReorderSuggestionsHandler wires the handler.
func NewReorderSuggestionsHandler(stock LowStockReader, r ReorderReader) ReorderSuggestionsHandler {
	return ReorderSuggestionsHandler{stock: stock, r: r}
}

// Handle returns the products, then the packing material, still under their reorder level once the open
// orders are counted. The open orders are read first, so a covered item takes none of the limit.
func (h ReorderSuggestionsHandler) Handle(ctx context.Context, q ReorderSuggestionsQuery) (ReorderSuggestions, error) {
	out := ReorderSuggestions{Items: []ReorderSuggestion{}}
	for _, kind := range []string{ReorderKindProduct, ReorderKindMaterial} {
		open, err := h.r.OpenOrderQty(ctx, q.TenantID, kind)
		if err != nil {
			return ReorderSuggestions{}, fmt.Errorf("purchase query: open order quantities: %w", err)
		}
		var items []LowStockItem
		if kind == ReorderKindProduct {
			items, err = h.stock.ProductsBelowReorder(ctx, q.TenantID, q.Today, open, ReorderLimit+1)
		} else {
			items, err = h.r.MaterialsBelowReorder(ctx, q.TenantID, open, ReorderLimit+1)
		}
		if err != nil {
			return ReorderSuggestions{}, fmt.Errorf("purchase query: %ss below reorder: %w", kind, err)
		}
		if len(items) > ReorderLimit {
			items, out.Truncated = items[:ReorderLimit], true
		}
		more, err := h.suggest(ctx, q.TenantID, kind, items, open)
		if err != nil {
			return ReorderSuggestions{}, err
		}
		out.Items = append(out.Items, more...)
	}
	return out, nil
}

func (h ReorderSuggestionsHandler) suggest(ctx context.Context, tenantID tenancy.ID, kind string, items []LowStockItem, open map[string]int64) ([]ReorderSuggestion, error) {
	if len(items) == 0 {
		return nil, nil
	}
	ids := make([]string, 0, len(items))
	for _, it := range items {
		ids = append(ids, it.ItemID)
	}
	last, err := h.r.LastPurchases(ctx, tenantID, kind, ids)
	if err != nil {
		return nil, fmt.Errorf("purchase query: last purchases: %w", err)
	}
	out := make([]ReorderSuggestion, 0, len(items))
	for _, it := range items {
		s := ReorderSuggestion{Kind: kind, ItemID: it.ItemID, Name: it.Name, OnHand: it.OnHand, ReorderLevel: it.ReorderLevel,
			OnOrder: open[it.ItemID], SuggestedQty: it.ReorderLevel - it.OnHand - open[it.ItemID]}
		if lp, ok := last[it.ItemID]; ok {
			s.Last = &lp
		}
		out = append(out, s)
	}
	return out, nil
}
