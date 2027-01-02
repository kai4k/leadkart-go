package ports

import (
	"github.com/leadkart/leadkart-go/internal/common/gststate"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// ListSpecs are the crm module's lists in the one list-key namespace (ADR 0089, list sort and
// filter): each list's key, route, offered sorts, view sorts, filters and saved-view page keys, plus
// any report it serves ("reports.<kebab-key>"). internal/host/listregistry assembles every module's;
// TestListSpecs_MatchOpenAPISortEnums holds each routed one to its OpenAPI operation. Each spec is
// one unexported package var here, answered as the same pointer on every call: the registry seals it
// at startup and the list's handlers parse through it (listquery.Seal). Its lists join as they adopt
// the shared grammar.
func ListSpecs() []*listquery.ListSpec {
	return []*listquery.ListSpec{leadsList, followUpsList, callsSpec, funnelSpec, lostReasonsSpec, leadAgeingSpec, callsByHourSpec}
}

func currentStateCodes() []string {
	states := gststate.Current()
	codes := make([]string, len(states))
	for i, s := range states {
		codes[i] = s.GSTCode
	}
	return codes
}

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
		"medicine_system", "product_range", "dosage_form", "tag", "name", "phone", "gstin",
		"created_from", "created_to", "converted_from", "converted_to", "last_contacted_from", "last_contacted_to",
		"not_contacted_since", "follow_up", "has_phone", "has_gst", "has_drug_licence", "owner", "team",
		"missing", "handover",
	},
	PageKeys: []string{"owner", "team"},
	URLValues: map[string]listquery.Param{
		"stage":               listquery.Enum("new", "contacted", "interested", "negotiation", "converted", "lost"),
		"temperature":         listquery.Enum("hot", "warm", "cold", "dead"),
		"source":              listquery.Enum("purchased", "manual", "imported"),
		"state":               listquery.Enum(currentStateCodes()...),
		"pincode":             listquery.Number(100_000, 999_999),
		"business_type":       listquery.Enum("PCD", "ThirdParty"),
		"medicine_system":     listquery.Enum("Allopathic", "Ayurvedic"),
		"created_from":        listquery.Date(),
		"created_to":          listquery.Date(),
		"converted_from":      listquery.Date(),
		"converted_to":        listquery.Date(),
		"last_contacted_from": listquery.Date(),
		"last_contacted_to":   listquery.Date(),
		"not_contacted_since": listquery.Date(),
		"follow_up":           listquery.Enum("overdue", "today", "week", "none"),
		"has_phone":           listquery.Bool(),
		"has_gst":             listquery.Bool(),
		"has_drug_licence":    listquery.Bool(),
		"missing":             listquery.Enum(crmlead.GapFields()...),
		"handover":            listquery.ID(), // one handover or bulk call, never a member
	},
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
	URLValues: map[string]listquery.Param{
		"due":      listquery.Enum("overdue", "today", "upcoming"),
		"due_from": listquery.Date(),
		"due_to":   listquery.Date(),
		"type":     listquery.Enum("callback", "mature_lead", "manual", "first_call"),
	},
}

// callsSpec is GET /api/v1/crm/calls, the company's calls, newest first by default.
var callsSpec = &listquery.ListSpec{
	Key:   "crm.calls",
	Route: "GET /api/v1/crm/calls",
	Sorts: []listquery.SortOption{
		{Sort: listquery.Sort{Key: "logged", Dir: listquery.Desc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: "logged", Dir: listquery.Asc}, Kind: pagination.ValueTime},
	},
	Filters: []string{"from", "to", "logged_by", "outcome", "lead_id"},
	URLValues: map[string]listquery.Param{
		"from": listquery.Date(), "to": listquery.Date(), "logged_by": listquery.ID(), "lead_id": listquery.ID(),
		"outcome": listquery.Enum(callOutcomes()...),
	},
}

func callOutcomes() []string {
	return []string{"connected", "no_answer", "busy", "wrong_number", "not_interested", "interested", "callback_requested", "converted", "other"}
}

func compareParam() listquery.Param {
	return listquery.Enum(tablehttp.ComparePreviousPeriod, tablehttp.ComparePreviousYear)
}

var funnelSpec = &listquery.ListSpec{
	Key:     "reports.crm-funnels",
	Route:   "GET /api/v1/crm/reports/funnels",
	Sorts:   tablehttp.ReportSorts(funnelColumns(0)),
	Filters: []string{"from", "to", "rep", "source", "state"},
	URLValues: map[string]listquery.Param{
		"from": listquery.Date(), "to": listquery.Date(), "rep": listquery.ID(),
		"source": listquery.Enum("purchased", "manual", "imported"), "state": listquery.Enum(currentStateCodes()...),
	},
}

var lostReasonsSpec = &listquery.ListSpec{
	Key:     "reports.lost-reasons",
	Route:   "GET /api/v1/crm/reports/lost-reasons",
	Sorts:   tablehttp.ReportSorts(lostReasonColumns(0)),
	Filters: []string{"from", "to", "rep", "source", "group", "compare"},
	URLValues: map[string]listquery.Param{
		"from": listquery.Date(), "to": listquery.Date(), "rep": listquery.ID(), "compare": compareParam(),
		"source": listquery.Enum("purchased", "manual", "imported"), "group": listquery.Enum("rep", "source"),
	},
}

var leadAgeingSpec = &listquery.ListSpec{
	Key:     "reports.lead-ageings",
	Route:   "GET /api/v1/crm/reports/lead-ageings",
	Sorts:   tablehttp.ReportSorts(leadAgeingColumns(0)),
	Filters: []string{"from", "to", "basis", "rep", "stage", "temperature", "source", "group"},
	URLValues: map[string]listquery.Param{
		"from": listquery.Date(), "to": listquery.Date(), "rep": listquery.ID(),
		"basis": listquery.Enum("created", "last_contact"), "stage": listquery.Enum("new", "contacted", "interested", "negotiation"),
		"temperature": listquery.Enum("hot", "warm", "cold", "dead"), "source": listquery.Enum("purchased", "manual", "imported"),
		"group": listquery.Enum("rep", "stage"),
	},
}

var callsByHourSpec = &listquery.ListSpec{
	Key:     "reports.hourly-calls",
	Route:   "GET /api/v1/crm/reports/hourly-calls",
	Sorts:   tablehttp.ReportSorts(callsByHourColumns(0)),
	Filters: []string{"from", "to", "rep", "outcome"},
	URLValues: map[string]listquery.Param{
		"from": listquery.Date(), "to": listquery.Date(), "rep": listquery.ID(),
		"outcome": listquery.Enum(callOutcomes()...),
	},
}
