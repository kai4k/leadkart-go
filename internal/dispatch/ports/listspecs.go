package ports

import (
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
)

// ListSpecs are the dispatch module's lists in the one list-key namespace (ADR 0089). Each spec is one unexported
// package var, answered as the same pointer on every call: the registry seals it at startup and the list's handler
// parses through it (listquery.Seal).
func ListSpecs() []*listquery.ListSpec {
	return []*listquery.ListSpec{consignmentNotesSpec, registerSpec}
}

// consignmentNotesSpec is GET /dispatch/consignment-notes: the company's notes, newest first, or by when they were dispatched (newest first) or are expected (soonest first), the notes without that date last. Filters: statuses,
// carriers, failure reasons, ranges of business days, the order's owner or team, a prefix of the docket number and a
// prefix of the customer's name.
var consignmentNotesSpec = &listquery.ListSpec{
	Key:   pagination.ListDispatchConsignmentNotes,
	Route: "GET /api/v1/dispatch/consignment-notes",
	Sorts: []listquery.SortOption{
		{Sort: listquery.Sort{Key: "created", Dir: listquery.Desc}, Kind: pagination.ValueTime},
		{Sort: listquery.Sort{Key: "dispatched", Dir: listquery.Desc}, Kind: pagination.ValueTime.Nullable()},
		{Sort: listquery.Sort{Key: "expected_delivery", Dir: listquery.Asc}, Kind: pagination.ValueTime.Nullable()},
	},
	Filters:  []string{"status", "carrier", "failure_reason", "created_from", "created_to", "dispatched_from", "dispatched_to", "owner", "team", "docket", "customer", "eway"},
	PageKeys: []string{"owner", "team"},
	URLValues: map[string]listquery.Param{
		"status":          listquery.Enum("pending", "dispatching", "dispatch_failed", "dispatched", "in_transit", "delivered", "failed", "withdrawn"),
		"created_from":    listquery.Date(),
		"created_to":      listquery.Date(),
		"dispatched_from": listquery.Date(),
		"dispatched_to":   listquery.Date(),
		"eway":            listquery.Enum("missing", "recorded"),
	},
}

// registerSpec is the dispatch register report.
var registerSpec = &listquery.ListSpec{
	Key:     "reports.dispatch-registers",
	Route:   "GET /api/v1/dispatch/reports/dispatch-registers",
	Sorts:   tablehttp.ReportSorts(registerColumns(0)),
	Filters: []string{"from", "to", "carrier", "status", "late_only", "group", "compare"},
	URLValues: map[string]listquery.Param{
		"from": listquery.Date(), "to": listquery.Date(), "late_only": listquery.Bool(),
		"status":  listquery.Enum("pending", "dispatching", "dispatch_failed", "dispatched", "in_transit", "delivered", "failed", "withdrawn"),
		"group":   listquery.Enum("carrier", "customer", "status"),
		"compare": listquery.Enum(tablehttp.ComparePreviousPeriod, tablehttp.ComparePreviousYear),
	},
}
