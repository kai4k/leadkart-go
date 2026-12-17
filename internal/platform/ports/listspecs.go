package ports

import (
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
)

// ListSpecs are the platform module's lists in the one list-key namespace (ADR 00NN, list sort and
// filter): each list's key, route, offered sorts, view sorts, filters and saved-view page keys, plus
// any report it serves ("reports.<kebab-key>"). cmd/internal/listregistry assembles every module's;
// TestListSpecs_MatchOpenAPISortEnums holds each routed one to its OpenAPI operation. Each spec is
// one unexported package var here, answered as the same pointer on every call: the registry seals it
// at startup and the list's handlers parse through it (listquery.Seal). Its lists join as they adopt
// the shared grammar.
func ListSpecs() []*listquery.ListSpec {
	return []*listquery.ListSpec{entitlementsSpec, marketplaceLeadsSpec, purchasesSpec, walletEntriesSpec}
}

// entitlementsSpec is the staff's list of company entitlements (platform.lead_entitlements): the allowance
// used, most first, is the default; the end date (companies with none last); the company's name.
var entitlementsSpec = &listquery.ListSpec{
	Key:   "platform.lead_entitlements",
	Route: "GET /api/v1/platform/lead-entitlements",
	Sorts: []listquery.SortOption{
		{Sort: listquery.Sort{Key: "allowance_used", Dir: listquery.Desc}, Kind: pagination.ValueNum},
		{Sort: listquery.Sort{Key: "ends_on", Dir: listquery.Asc}, Kind: pagination.ValueTime.Nullable()},
		{Sort: listquery.Sort{Key: "company_name", Dir: listquery.Asc}, Kind: pagination.ValueText},
	},
	Filters: []string{"mode", "ended", "q"},
}

// marketplaceLeadsSpec is a company's browse of the leads it may still buy (platform.marketplace_leads): newest verified
// first is the default, then price, slots left and the order value the lead plans. The order-value sort keys on a rank and
// then a time, so its cursor carries both. Every filter is one of the keys the browse reads.
var marketplaceLeadsSpec = &listquery.ListSpec{
	Key:   "platform.marketplace_leads",
	Route: "GET /api/v1/marketplace/leads",
	Sorts: []listquery.SortOption{
		{Sort: listquery.Sort{Key: "last_verified_at", Dir: listquery.Desc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: "price", Dir: listquery.Asc}, Kind: pagination.ValueNum},
		{Sort: listquery.Sort{Key: "price", Dir: listquery.Desc}, Kind: pagination.ValueNum},
		{Sort: listquery.Sort{Key: "slots", Dir: listquery.Desc}, Kind: pagination.ValueNum},
		{Sort: listquery.Sort{Key: "order_value", Dir: listquery.Desc}, Kind: pagination.ValueTimeNum},
	},
	Filters: []string{
		"state", "district", "city", "pincode_prefix", "business_type", "medicine_system", "order_value", "buy_timeline", "tier",
		"product_ranges", "dosage_forms", "has_drug_licence", "has_gst", "gst_verified", "exclusive", "price_min", "price_max",
		"verified_within_days", "slots_min", "q",
	},
}

// purchasesSpec is a company's My purchases (platform.marketplace_purchases): the newest first is the default, or the oldest
// first. The dates are `purchased_from` and `purchased_to` (IST days, inclusive).
var purchasesSpec = &listquery.ListSpec{
	Key:   "platform.marketplace_purchases",
	Route: "GET /api/v1/marketplace/purchases",
	Sorts: []listquery.SortOption{
		{Sort: listquery.Sort{Key: "purchased_at", Dir: listquery.Desc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: "purchased_at", Dir: listquery.Asc}, Kind: pagination.ValueTime},
	},
	Filters: []string{"state", "pricing_mode", "tier", "purchased_from", "purchased_to", "q"},
}

// walletEntriesSpec is a company's allowance statement (platform.lead_wallet_entries): the newest first is the default, or the
// oldest first. The dates are `at_from` and `at_to` (IST days, inclusive).
var walletEntriesSpec = &listquery.ListSpec{
	Key:   "platform.lead_wallet_entries",
	Route: "GET /api/v1/lead-wallet/entries",
	Sorts: []listquery.SortOption{
		{Sort: listquery.Sort{Key: "at", Dir: listquery.Desc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: "at", Dir: listquery.Asc}, Kind: pagination.ValueTime},
	},
	Filters: []string{"kind", "at_from", "at_to"},
}
