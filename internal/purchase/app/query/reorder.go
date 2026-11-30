package query

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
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

// LowStockProducts answers the products under their reorder level, counting sellable stock only (the
// Inventory rule of its own low-stock alert). Bound at the composition root to Inventory's reader.
type LowStockProducts interface {
	ProductsBelowReorder(ctx context.Context, tenantID tenant.ID, today time.Time, limit int) ([]LowStockItem, error)
}

// ReorderReader is Purchase's side of the suggestions: packing material at or under its reorder level, what
// is on order and not yet received, and the last purchase of each item.
type ReorderReader interface {
	MaterialsBelowReorder(ctx context.Context, tenantID tenant.ID, limit int) ([]LowStockItem, error)
	OpenOrderQty(ctx context.Context, tenantID tenant.ID, kind string, itemIDs []string) (map[string]int64, error)
	LastPurchases(ctx context.Context, tenantID tenant.ID, kind string, itemIDs []string) (map[string]LastPurchase, error)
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
	TenantID tenant.ID
	Today    time.Time
}

// ReorderLimit bounds each kind of the suggestions (the lowest stock first).
const ReorderLimit = 100

// ReorderSuggestionsHandler lists what to order (MARG's "order to party" from reorder levels).
type ReorderSuggestionsHandler struct {
	stock LowStockProducts
	r     ReorderReader
}

// NewReorderSuggestionsHandler wires the handler.
func NewReorderSuggestionsHandler(stock LowStockProducts, r ReorderReader) ReorderSuggestionsHandler {
	return ReorderSuggestionsHandler{stock: stock, r: r}
}

// Handle returns the products, then the packing material, still under their reorder level once the open
// orders are counted.
func (h ReorderSuggestionsHandler) Handle(ctx context.Context, q ReorderSuggestionsQuery) ([]ReorderSuggestion, error) {
	products, err := h.stock.ProductsBelowReorder(ctx, q.TenantID, q.Today, ReorderLimit)
	if err != nil {
		return nil, fmt.Errorf("purchase query: products below reorder: %w", err)
	}
	materials, err := h.r.MaterialsBelowReorder(ctx, q.TenantID, ReorderLimit)
	if err != nil {
		return nil, fmt.Errorf("purchase query: materials below reorder: %w", err)
	}
	out, err := h.suggest(ctx, q.TenantID, ReorderKindProduct, products)
	if err != nil {
		return nil, err
	}
	more, err := h.suggest(ctx, q.TenantID, ReorderKindMaterial, materials)
	return append(out, more...), err
}

func (h ReorderSuggestionsHandler) suggest(ctx context.Context, tenantID tenant.ID, kind string, items []LowStockItem) ([]ReorderSuggestion, error) {
	out := []ReorderSuggestion{}
	if len(items) == 0 {
		return out, nil
	}
	ids := make([]string, 0, len(items))
	for _, it := range items {
		ids = append(ids, it.ItemID)
	}
	open, err := h.r.OpenOrderQty(ctx, tenantID, kind, ids)
	if err != nil {
		return nil, fmt.Errorf("purchase query: open order quantities: %w", err)
	}
	last, err := h.r.LastPurchases(ctx, tenantID, kind, ids)
	if err != nil {
		return nil, fmt.Errorf("purchase query: last purchases: %w", err)
	}
	for _, it := range items {
		need := it.ReorderLevel - it.OnHand - open[it.ItemID]
		if need <= 0 {
			continue // already on order
		}
		s := ReorderSuggestion{Kind: kind, ItemID: it.ItemID, Name: it.Name, OnHand: it.OnHand, ReorderLevel: it.ReorderLevel,
			OnOrder: open[it.ItemID], SuggestedQty: need}
		if lp, ok := last[it.ItemID]; ok {
			s.Last = &lp
		}
		out = append(out, s)
	}
	return out, nil
}
