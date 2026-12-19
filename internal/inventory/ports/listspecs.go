package ports

import (
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
)

// ListSpecs are the inventory module's lists in the one list-key namespace (ADR 0089, list sort and
// filter): each list's key, route, offered sorts, view sorts, filters and saved-view page keys, plus
// any report it serves ("reports.<kebab-key>"). cmd/internal/listregistry assembles every module's;
// TestListSpecs_MatchOpenAPISortEnums holds each routed one to its OpenAPI operation. Each spec is
// one unexported package var here, answered as the same pointer on every call: the registry seals it
// at startup and the list's handlers parse through it (listquery.Seal). Its lists join as they adopt
// the shared grammar.
func ListSpecs() []*listquery.ListSpec {
	return []*listquery.ListSpec{productListSpec, batchRegisterSpec, movementRegisterSpec}
}

// productListSpec is GET /inventory/products: the medicines, newest first by default, or by name, units held, soonest
// expiry or stock value. Filters: the status, a search of code and
// name, the category, dosage form, maker, drug schedule, GST rate (several of each), an HSN prefix, the stock views
// and a gap.
var productListSpec = &listquery.ListSpec{
	Key:   pagination.ListInventoryProducts,
	Route: "GET /api/v1/inventory/products",
	Sorts: []listquery.SortOption{
		{Sort: listquery.Sort{Key: "created", Dir: listquery.Desc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: "name", Dir: listquery.Asc}, Kind: pagination.ValueText},
		{Sort: listquery.Sort{Key: "on_hand", Dir: listquery.Desc}, Kind: pagination.ValueNum},
		{Sort: listquery.Sort{Key: "on_hand", Dir: listquery.Asc}, Kind: pagination.ValueNum},
		{Sort: listquery.Sort{Key: "nearest_expiry", Dir: listquery.Asc}, Kind: pagination.ValueTime.Nullable()},
		{Sort: listquery.Sort{Key: "stock_value", Dir: listquery.Desc}, Kind: pagination.ValueNum},
	},
	Filters: []string{"status", "search", "category", "dosage_form", "manufacturer", "schedule", "gst_rate", "hsn", "low_stock", "out_of_stock", "quarantined", "expiring_within_days", "own_brand", "missing"},
}

// batchRegisterSpec is GET /inventory/batches: every batch of the company by expiry (soonest first by default, the
// undated last), by stock on hand or by when it was received. Filters: one medicine, a status, stock in hand, an expiry
// range or horizon, the maker, and q, a prefix of the batch number.
var batchRegisterSpec = &listquery.ListSpec{
	Key:   pagination.ListInventoryBatches,
	Route: "GET /api/v1/inventory/batches",
	Sorts: []listquery.SortOption{
		{Sort: listquery.Sort{Key: "expiry", Dir: listquery.Asc}, Kind: pagination.ValueTime.Nullable()},
		{Sort: listquery.Sort{Key: "quantity", Dir: listquery.Desc}, Kind: pagination.ValueNum},
		{Sort: listquery.Sort{Key: "received", Dir: listquery.Desc}, Kind: pagination.ValueTime},
	},
	Filters: []string{"product_id", "status", "has_stock", "expiring_within_days", "expiry_from", "expiry_to", "maker", "q"},
}

// movementRegisterSpec is GET /inventory/movements: the stock movements of the whole company, newest first by
// default. Filters: the types, one medicine, one batch and a range of business days.
var movementRegisterSpec = &listquery.ListSpec{
	Key:   pagination.ListInventoryMovements,
	Route: "GET /api/v1/inventory/movements",
	Sorts: []listquery.SortOption{
		{Sort: listquery.Sort{Key: "occurred", Dir: listquery.Desc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: "occurred", Dir: listquery.Asc}, Kind: pagination.ValueTime},
	},
	Filters: []string{"type", "product_id", "batch_id", "occurred_from", "occurred_to"},
}
