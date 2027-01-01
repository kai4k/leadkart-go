package ports

import (
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

// getSummary answers GET /api/v1/purchase/summary: what waits to be received, billed and paid. It is the
// landing of the Purchase app and the data the Home facts of the owner, the office and accounts are built
// from (the Home lanes themselves are the integrator's).
func (s server) getSummary(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	today, ok := s.today(w, r)
	if !ok {
		return
	}
	pu := permission.IdentityPermissions.Purchase
	sections := query.SummarySections{Orders: hasPermission(r, pu.Orders.Read), Billing: hasPermission(r, pu.Bills.Read),
		Payables: hasPermission(r, pu.Payments.Read), Materials: hasPermission(r, pu.Materials.Read)}
	v, err := s.a.Queries.Summary.Handle(r.Context(), query.SummaryQuery{TenantID: tid, Today: today, Sections: sections})
	if err != nil {
		s.fail(w, r, err, "purchase summary")
		return
	}
	writeOK(w, summaryDto(v))
}

// ReorderSuggestionDto is one item to order (PUR-I21): under its reorder level once what is on order is
// counted, with the quantity that takes it back to the level and its last supplier and rate.
type ReorderSuggestionDto struct {
	Kind             string `json:"kind"`
	ItemID           string `json:"item_id"`
	Name             string `json:"name"`
	OnHand           int64  `json:"on_hand"`
	ReorderLevel     int64  `json:"reorder_level"`
	OnOrder          int64  `json:"on_order"`
	SuggestedQty     int64  `json:"suggested_qty"`
	LastSupplierID   string `json:"last_supplier_id,omitzero"`
	LastSupplierName string `json:"last_supplier_name,omitzero"`
	LastRatePaise    int64  `json:"last_rate_paise,omitzero"`
	LastReceivedOn   string `json:"last_received_on,omitzero"`
}

// ReorderSuggestionsResponse is the body of GET /purchase/reorder-suggestions.
type ReorderSuggestionsResponse struct {
	Items []ReorderSuggestionDto `json:"items"`
	// Truncated: more items of a kind need ordering than one answer lists.
	Truncated bool `json:"truncated"`
}

// reorderSuggestions answers GET /api/v1/purchase/reorder-suggestions: products (sellable stock, the
// Inventory low-stock rule) and packing material under their reorder level once the open orders are
// counted, lowest first, at most query.ReorderLimit of each kind.
func (s server) reorderSuggestions(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	today, ok := s.today(w, r)
	if !ok {
		return
	}
	rows, err := s.a.Queries.ReorderSuggestions.Handle(r.Context(), query.ReorderSuggestionsQuery{TenantID: tid, Today: today})
	if err != nil {
		s.fail(w, r, err, "reorder suggestions")
		return
	}
	out := ReorderSuggestionsResponse{Items: make([]ReorderSuggestionDto, 0, len(rows.Items)), Truncated: rows.Truncated}
	for _, x := range rows.Items {
		d := ReorderSuggestionDto{Kind: x.Kind, ItemID: x.ItemID, Name: x.Name, OnHand: x.OnHand, ReorderLevel: x.ReorderLevel,
			OnOrder: x.OnOrder, SuggestedQty: x.SuggestedQty}
		if x.Last != nil {
			d.LastSupplierID, d.LastSupplierName, d.LastRatePaise, d.LastReceivedOn = x.Last.SupplierID, x.Last.SupplierName, x.Last.RatePaise, day(x.Last.ReceivedOn)
		}
		out.Items = append(out.Items, d)
	}
	writeOK(w, out)
}
