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
func ListSpecs() []*listquery.ListSpec { return []*listquery.ListSpec{entitlementsSpec} }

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
