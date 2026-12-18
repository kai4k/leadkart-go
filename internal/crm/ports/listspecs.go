package ports

import (
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
)

// ListSpecs are the crm module's lists in the one list-key namespace (ADR 0089, list sort and
// filter): each list's key, route, offered sorts, view sorts, filters and saved-view page keys, plus
// any report it serves ("reports.<kebab-key>"). cmd/internal/listregistry assembles every module's;
// TestListSpecs_MatchOpenAPISortEnums holds each routed one to its OpenAPI operation. Each spec is
// one unexported package var here, answered as the same pointer on every call: the registry seals it
// at startup and the list's handlers parse through it (listquery.Seal). Its lists join as they adopt
// the shared grammar.
func ListSpecs() []*listquery.ListSpec { return []*listquery.ListSpec{leadsList, followUpsList} }

// the views a list serves from a statement of its own, which offer only their default order
var createdOnly = []string{"created:desc"}

// leadsList is GET /api/v1/crm/leads. The first sort is the default; a nullable sort's cursor carries
// the null segment (never-contacted leads come first on last_contacted:asc and last on :desc, leads with
// no pending reminder last on next_follow_up:asc).
var leadsList = &listquery.ListSpec{
	Key:   "crm.leads",
	Route: "GET /api/v1/crm/leads",
	Sorts: []listquery.SortOption{
		{Sort: listquery.Sort{Key: "created", Dir: listquery.Desc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: "created", Dir: listquery.Asc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: "last_contacted", Dir: listquery.Desc}, Kind: pagination.ValueTime.Nullable()},
		{Sort: listquery.Sort{Key: "last_contacted", Dir: listquery.Asc}, Kind: pagination.ValueTime.Nullable()},
		{Sort: listquery.Sort{Key: "next_follow_up", Dir: listquery.Asc}, Kind: pagination.ValueTime.Nullable()},
		{Sort: listquery.Sort{Key: "name", Dir: listquery.Asc}, Kind: pagination.ValueText},
		{Sort: listquery.Sort{Key: "name", Dir: listquery.Desc}, Kind: pagination.ValueText},
		{Sort: listquery.Sort{Key: "temperature", Dir: listquery.Desc}, Kind: pagination.ValueTimeNum},
	},
	// the customers' gaps and a handover batch read statements of their own; the pool, the manual slice and the imported slice read the ordinary
	// statements, but their partial indexes and plan gates cover created:desc only, so no other sort is offered inside them
	ViewSorts: map[string][]string{
		"unassigned": createdOnly,
		"manual":     createdOnly,
		"imported":   createdOnly,
		"missing":    createdOnly,
		"handover":   createdOnly,
	},
	Filters: []string{
		"stage", "temperature", "source", "city", "district", "state", "pincode", "business_type",
		"medicine_system", "product_range", "dosage_form", "name", "phone", "gstin",
		"created_from", "created_to", "converted_from", "converted_to", "last_contacted_from", "last_contacted_to",
		"not_contacted_since", "follow_up", "has_phone", "has_gst", "has_drug_licence", "owner", "team",
	},
	PageKeys: []string{"owner", "team"},
}

// followUpsList is GET /api/v1/crm/reminders, the follow-ups worklist: the pending reminders by due time,
// soonest first by default. `owner` and `team` name the member a reminder reminds (`owner=none` is not offered).
var followUpsList = &listquery.ListSpec{
	Key:   "crm.follow_ups",
	Route: "GET /api/v1/crm/reminders",
	Sorts: []listquery.SortOption{
		{Sort: listquery.Sort{Key: "due", Dir: listquery.Asc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: "due", Dir: listquery.Desc}, Kind: pagination.ValueTime},
	},
	Filters:  []string{"due", "due_from", "due_to", "type", "owner", "team", "phone", "name"},
	PageKeys: []string{"owner", "team"},
}
