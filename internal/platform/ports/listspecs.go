package ports

import (
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
)

// ListSpecs are the platform module's lists in the one list-key namespace (ADR 0089, list sort and
// filter): each list's key, route, offered sorts, view sorts, filters and saved-view page keys, plus
// any report it serves ("reports.<kebab-key>"). internal/host/listregistry assembles every module's;
// TestListSpecs_MatchOpenAPISortEnums holds each routed one to its OpenAPI operation. Each spec is
// one unexported package var here, answered as the same pointer on every call: the registry seals it
// at startup and the list's handlers parse through it (listquery.Seal). Its lists join as they adopt
// the shared grammar.
func ListSpecs() []*listquery.ListSpec {
	return []*listquery.ListSpec{cataloguesSpec, contactCallsSpec, contactUploadsSpec, contactsSpec, entitlementsSpec, marketplaceLeadsSpec, purchasesSpec, walletEntriesSpec}
}

// maxViewPaise bounds a stored price filter below ten digits, so no mobile number fits.
const maxViewPaise = 999_999_999

// contactUploadsSpec is the staff's list of bulk contact uploads (platform.contact_uploads): the newest upload first is the default, or the
// oldest first. It has no filter.
var contactUploadsSpec = &listquery.ListSpec{
	Key:   "platform.contact_uploads",
	Route: "GET /api/v1/platform/contact-uploads",
	Sorts: []listquery.SortOption{
		{Sort: listquery.Sort{Key: "uploaded_at", Dir: listquery.Desc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: "uploaded_at", Dir: listquery.Asc}, Kind: pagination.ValueTime},
	},
}

// cataloguesSpec is the staff's catalogue of every lead (platform.catalogue_leads): the newest verified first is the default, then the most
// bought and the fewest slots left. The verified dates are `verified_from` and `verified_to` (IST days, inclusive); q is a mobile number or the
// words of a lead's place and products.
var cataloguesSpec = &listquery.ListSpec{
	Key:   "platform.catalogue_leads",
	Route: "GET /api/v1/platform/catalogue/leads",
	Sorts: []listquery.SortOption{
		{Sort: listquery.Sort{Key: "last_verified_at", Dir: listquery.Desc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: "purchase_count", Dir: listquery.Desc}, Kind: pagination.ValueNum},
		{Sort: listquery.Sort{Key: "slots", Dir: listquery.Asc}, Kind: pagination.ValueNum},
	},
	Filters: []string{"listing_state", "availability", "tier", "verified_via", "gst_verified", "verified_from", "verified_to", "q"},
	URLValues: map[string]listquery.Param{
		"listing_state": listquery.Enum("listed", "unlisted"),
		"availability":  listquery.Enum("open", "sold_out"),
		"tier":          listquery.Enum("standard", "priority", "premium"),
		"verified_via":  listquery.Enum("call", "batch"),
		"gst_verified":  listquery.Bool(),
		"verified_from": listquery.Date(),
		"verified_to":   listquery.Date(),
	},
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
	URLValues: map[string]listquery.Param{
		"mode":  listquery.Enum("paid", "complimentary"),
		"ended": listquery.Bool(),
	},
}

// marketplaceLeadsSpec is a company's browse of the leads it may still buy (platform.marketplace_leads): newest verified
// first is the default, then price, slots left and the order value the lead plans. The order-value sort keys on a rank and
// then a time, so its cursor carries both. Every filter is one of the keys the browse reads.
var marketplaceLeadsSpec = &listquery.ListSpec{
	Key:   query.MarketplaceLeadsListKey,
	Route: "GET /api/v1/marketplace/leads",
	Sorts: []listquery.SortOption{
		{Sort: listquery.Sort{Key: "last_verified_at", Dir: listquery.Desc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: "price", Dir: listquery.Asc}, Kind: pagination.ValueNum},
		{Sort: listquery.Sort{Key: "price", Dir: listquery.Desc}, Kind: pagination.ValueNum},
		{Sort: listquery.Sort{Key: "slots", Dir: listquery.Desc}, Kind: pagination.ValueTimeNum},
		{Sort: listquery.Sort{Key: "order_value", Dir: listquery.Desc}, Kind: pagination.ValueTimeNum},
	},
	Filters: []string{
		"state", "district", "city", "pincode_prefix", "business_type", "medicine_system", "order_value", "buy_timeline", "tier",
		"product_ranges", "dosage_forms", "has_drug_licence", "has_gst", "gst_verified", "exclusive", "price_min", "price_max",
		"verified_within_days", "slots_min", "q",
	},
	URLValues: map[string]listquery.Param{
		"pincode_prefix":       listquery.Number(100, 999),
		"business_type":        listquery.Enum("PCD", "ThirdParty"),
		"medicine_system":      listquery.Enum("Allopathic", "Ayurvedic"),
		"order_value":          listquery.Enum("Below5000", "Upto25000", "Upto50000", "Above50000"),
		"buy_timeline":         listquery.Enum("WithinWeek", "Within15Days", "WithinMonth"),
		"tier":                 listquery.Enum("standard", "priority", "premium"),
		"has_drug_licence":     listquery.Bool(),
		"has_gst":              listquery.Bool(),
		"gst_verified":         listquery.Bool(),
		"exclusive":            listquery.Bool(),
		"price_min":            listquery.Number(0, maxViewPaise),
		"price_max":            listquery.Number(0, maxViewPaise),
		"verified_within_days": listquery.Enum("7", "30", "90"),
		"slots_min":            listquery.Number(1, 1000),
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
	URLValues: map[string]listquery.Param{
		"state":          listquery.Enum("pending", "confirmed", "failed"),
		"pricing_mode":   listquery.Enum("complimentary", "paid"),
		"tier":           listquery.Enum("standard", "priority", "premium"),
		"purchased_from": listquery.Date(),
		"purchased_to":   listquery.Date(),
	},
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
	URLValues: map[string]listquery.Param{
		"kind":    listquery.Enum("complimentary_use", "charge"),
		"at_from": listquery.Date(),
		"at_to":   listquery.Date(),
	},
}

// The views of the supply console's list of contacts, by what `q` is: no search (the queue, oldest first by default), a name (the
// contacts whose name starts with it, in name order: a search answers in name order) or a mobile number (the holders of the number, in
// created order; the callback queue does not offer a number). A sort the view does not offer is 400 `sort_not_offered`.
const (
	contactsBrowseView = "browse"
	contactsNameView   = "name"
	contactsNumberView = "number"
)

// contactsSpec is the supply console's list of contacts (platform.unverified_contacts): oldest first is the default (the queue is
// worked from its oldest), or newest first, or the soonest callback first (which lists the busy contacts only); a name search is in
// name order. The dates are `created_from` and `created_to` (IST days, inclusive); q is a name prefix or a mobile number.
var contactsSpec = &listquery.ListSpec{
	Key:   "platform.unverified_contacts",
	Route: "GET /api/v1/platform/unverified-contacts",
	Sorts: []listquery.SortOption{
		{Sort: listquery.Sort{Key: "created_at", Dir: listquery.Asc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: "created_at", Dir: listquery.Desc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: "callback_at", Dir: listquery.Asc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: "contact_name", Dir: listquery.Asc}, Kind: pagination.ValueText},
	},
	ViewSorts: map[string][]string{
		contactsBrowseView: {"created_at:asc", "created_at:desc", "callback_at:asc"},
		contactsNameView:   {"contact_name:asc"},
		contactsNumberView: {"created_at:asc", "created_at:desc"},
	},
	Filters: []string{"state", "callback_due", "state_geo", "city", "created_from", "created_to", "q"},
	URLValues: map[string]listquery.Param{
		"state":        listquery.Enum("new", "in_call", "verified", "rejected", "busy"),
		"callback_due": listquery.Bool(),
		"created_from": listquery.Date(),
		"created_to":   listquery.Date(),
	},
}

// contactCallsSpec is the calls logged on one contact (platform.contact_calls): the newest first is the default.
var contactCallsSpec = &listquery.ListSpec{
	Key:   "platform.contact_calls",
	Route: "GET /api/v1/platform/unverified-contacts/{id}/calls",
	Sorts: []listquery.SortOption{
		{Sort: listquery.Sort{Key: "logged_at", Dir: listquery.Desc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: "logged_at", Dir: listquery.Asc}, Kind: pagination.ValueTime},
	},
}
