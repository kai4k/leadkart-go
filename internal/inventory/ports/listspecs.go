package ports

import (
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
)

// ListSpecs are the inventory module's lists in the one list-key namespace (ADR 0089, list sort and
// filter): each list's key, route, offered sorts, view sorts, filters and saved-view page keys, plus
// any report it serves ("reports.<kebab-key>"). internal/host/listregistry assembles every module's;
// TestListSpecs_MatchOpenAPISortEnums holds each routed one to its OpenAPI operation. Each spec is
// one unexported package var here, answered as the same pointer on every call: the registry seals it
// at startup and the list's handlers parse through it (listquery.Seal). Its lists join as they adopt
// the shared grammar.
func ListSpecs() []*listquery.ListSpec {
	return []*listquery.ListSpec{productListSpec, batchRegisterSpec, movementRegisterSpec, stockSummarySpec, stockPositionSpec, nearExpirySpec}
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
	URLValues: map[string]listquery.Param{
		"status":               listquery.Enum("active", "inactive", "all"),
		"low_stock":            listquery.Bool(),
		"out_of_stock":         listquery.Bool(),
		"quarantined":          listquery.Bool(),
		"own_brand":            listquery.Bool(),
		"schedule":             listquery.ID(),
		"gst_rate":             listquery.ID(),
		"hsn":                  listquery.Digits(8),
		"expiring_within_days": listquery.Number(0, 36_500),
		"missing":              listquery.Enum("dosage_form", "pack_size", "hsn_code", "gst_rate", "drug_schedule", "batch.batch_number", "batch.expiry_date", "batch.mrp", "batch.purchase_price", "batch.manufacturer_name", "batch.manufacturing_licence_number", "batch.opening_stock"),
	},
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
	URLValues: map[string]listquery.Param{
		"product_id":           listquery.ID(),
		"status":               listquery.Enum("sellable", "quarantined", "expired", "all"),
		"has_stock":            listquery.Bool(),
		"expiring_within_days": listquery.Number(0, 36_500),
		"expiry_from":          listquery.Date(),
		"expiry_to":            listquery.Date(),
	},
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
	URLValues: map[string]listquery.Param{
		"type":          listquery.Enum("inbound", "outbound", "adjustment", "reservation", "release", "quarantine", "release_quarantine", "write_off", "return_to_maker", "purchase_reversal", "rebatch_out", "rebatch_in", "customer_return", "customer_return_quarantine", "maker_return_reversal", "customer_return_reversal", "customer_return_quarantine_reversal", "reversal"),
		"product_id":    listquery.ID(),
		"batch_id":      listquery.ID(),
		"occurred_from": listquery.Date(),
		"occurred_to":   listquery.Date(),
	},
}

// stockReportSpec is the spec of a stock report: every column sorts it.
func stockReportSpec(path string, columns func(int) []tablehttp.Column[query.StockRow], extra map[string]listquery.Param, dimensions ...string) *listquery.ListSpec {
	s := &listquery.ListSpec{
		Key: "reports." + path, Route: "GET " + reportsPath + path, Sorts: tablehttp.ReportSorts(columns(0)),
		Filters: []string{"from", "to", "product_id", "schedule_id", "manufacturer", "group", "compare"},
		URLValues: map[string]listquery.Param{
			"from": listquery.Date(), "to": listquery.Date(), "product_id": listquery.ID(), "schedule_id": listquery.ID(),
			"group":   listquery.Enum(dimensions...),
			"compare": listquery.Enum(tablehttp.ComparePreviousPeriod, tablehttp.ComparePreviousYear),
		},
	}
	for key, param := range extra {
		s.Filters = append(s.Filters, key)
		s.URLValues[key] = param
	}
	return s
}

var (
	stockSummarySpec = stockReportSpec("stock-summaries", stockSummaryColumns,
		map[string]listquery.Param{"with_movement": listquery.Bool()}, "manufacturer", "product")
	stockPositionSpec = stockReportSpec("stock-positions", stockPositionColumns,
		map[string]listquery.Param{"expiry_from": listquery.Date(), "expiry_to": listquery.Date()}, "manufacturer", "product")
	nearExpirySpec = stockReportSpec("near-expiries", nearExpiryColumns, nil, "expiry_month", "manufacturer")
)
